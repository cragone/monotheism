package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

type Server struct {
	db      *sql.DB
	limiter *limiter
	nonces  *nonceCache
	dataDir string
	cfg     Config
	fed     *http.Client
}

type User struct {
	Pubkey      string `json:"pubkey"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Bio         string `json:"bio"`
	CreatedAt   int64  `json:"created_at"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	Home        string `json:"home,omitempty"`
	Remote      bool   `json:"remote"`
	Signed      bool   `json:"signed"`
	Seq         int64  `json:"seq"`
}

type Post struct {
	ID        int64  `json:"id"`
	UID       string `json:"uid"`
	ParentID  *int64 `json:"parent_id"`
	Body      string `json:"body"`
	CreatedAt int64  `json:"created_at"`
	Author    struct {
		Pubkey      string `json:"pubkey"`
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		AvatarURL   string `json:"avatar_url,omitempty"`
	} `json:"author"`
	Likes    int  `json:"likes"`
	Dislikes int  `json:"dislikes"`
	Disliked bool `json:"disliked"`
	Replies  int  `json:"replies"`
	Liked    bool `json:"liked"`
}

var pubkeyRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func avatarURL(pubkey string, avatarAt int64) string {
	if avatarAt <= 0 {
		return ""
	}
	return fmt.Sprintf("/api/avatar/%s?v=%d", pubkey, avatarAt)
}

var usernameRe = regexp.MustCompile(`^[A-Za-z0-9_]{2,20}$`)

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, id, msg string) {
	writeJSON(w, code, map[string]string{"error": id, "message": msg})
}

func (s *Server) routes(mux *http.ServeMux) {
	api := http.NewServeMux()
	api.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	api.HandleFunc("GET /api/node", s.nodeAPI)
	api.HandleFunc("GET /api/me", s.getMe)
	api.HandleFunc("POST /api/events", s.postEvent)
	api.HandleFunc("POST /api/resolve", s.resolveHandle)
	api.HandleFunc("POST /api/import", s.importAccount)
	api.HandleFunc("PUT /api/me/avatar", s.putAvatar)
	api.HandleFunc("DELETE /api/me/avatar", s.deleteAvatar)
	api.HandleFunc("GET /api/avatar/{pubkey}", s.getAvatar)
	api.HandleFunc("GET /api/feed", s.feed)
	api.HandleFunc("GET /api/posts/{id}", s.getPost)
	api.HandleFunc("GET /api/users/{username}", s.getUser)
	mux.Handle("/api/", s.withAuth(api))
	s.fedRoutes(mux)
}

func (s *Server) userByKey(pub string) (*User, error) {
	var u User
	var avatarAt int64
	var sig string
	var remote int
	err := s.db.QueryRow(`SELECT pubkey,username,display_name,bio,created_at,avatar_updated_at,home,seq,sig,remote FROM users WHERE pubkey=?`, pub).
		Scan(&u.Pubkey, &u.Username, &u.DisplayName, &u.Bio, &u.CreatedAt, &avatarAt, &u.Home, &u.Seq, &sig, &remote)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	u.Remote, u.Signed = remote != 0, sig != ""
	if !u.Remote { // avatars are local-only; remote users fall back to initials
		u.AvatarURL = avatarURL(u.Pubkey, avatarAt)
	}
	return &u, err
}

// requireUser: signed request from an account that has claimed a username.
func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) *User {
	k := authedKey(r)
	if k == "" {
		writeErr(w, 401, "auth_required", "sign the request with your account key")
		return nil
	}
	u, err := s.userByKey(k)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return nil
	}
	if u == nil || u.Remote {
		writeErr(w, 403, "no_profile", "pick a username first")
		return nil
	}
	return u
}

func (s *Server) getMe(w http.ResponseWriter, r *http.Request) {
	k := authedKey(r)
	if k == "" {
		writeErr(w, 401, "auth_required", "sign the request with your account key")
		return
	}
	u, err := s.userByKey(k)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"pubkey": k, "user": u})
}

// A client-resized 256px JPEG is typically 10-40KB, so these are a generous
// but still-tight ceiling, well inside the 192KB withAuth body cap (auth.go)
// that bounds the whole signed request.
const maxAvatarB64 = 160_000 // ~120KB decoded
const maxAvatarBytes = 120 << 10
const maxAvatarPixels = 1024 // per dimension; client sends <=256px

func (s *Server) avatarPath(pubkey string) string {
	return filepath.Join(s.dataDir, "avatars", pubkey+".jpg")
}

// putAvatar accepts a base64-encoded JPEG/PNG in a normal signed JSON body
// (the client resizes images client-side before sending), validates it's a
// real, reasonably-sized image, and stores the decoded bytes as-is.
func (s *Server) putAvatar(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var in struct{ Image string }
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		writeErr(w, 400, "bad_json", "invalid json")
		return
	}
	if in.Image == "" || len(in.Image) > maxAvatarB64 {
		writeErr(w, 400, "bad_image", "image missing or too large")
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(in.Image)
	if err != nil || len(decoded) > maxAvatarBytes {
		writeErr(w, 400, "bad_image", "image missing or too large")
		return
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(decoded))
	if err != nil {
		writeErr(w, 400, "bad_image", "couldn't decode image")
		return
	}
	if cfg.Width > maxAvatarPixels || cfg.Height > maxAvatarPixels {
		writeErr(w, 400, "image_too_large", "image dimensions too large")
		return
	}
	if err := os.WriteFile(s.avatarPath(u.Pubkey), decoded, 0o644); err != nil {
		writeErr(w, 500, "io", err.Error())
		return
	}
	if _, err := s.db.Exec(`UPDATE users SET avatar_updated_at=? WHERE pubkey=?`, time.Now().Unix(), u.Pubkey); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	nu, _ := s.userByKey(u.Pubkey)
	writeJSON(w, 200, map[string]any{"pubkey": u.Pubkey, "user": nu})
}

func (s *Server) deleteAvatar(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	if err := os.Remove(s.avatarPath(u.Pubkey)); err != nil && !os.IsNotExist(err) {
		writeErr(w, 500, "io", err.Error())
		return
	}
	if _, err := s.db.Exec(`UPDATE users SET avatar_updated_at=0 WHERE pubkey=?`, u.Pubkey); err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	nu, _ := s.userByKey(u.Pubkey)
	writeJSON(w, 200, map[string]any{"pubkey": u.Pubkey, "user": nu})
}

// getAvatar is public and unsigned: an <img src> can't send the custom
// signing headers, and withAuth already passes unsigned requests through.
func (s *Server) getAvatar(w http.ResponseWriter, r *http.Request) {
	pubkey := r.PathValue("pubkey")
	if !pubkeyRe.MatchString(pubkey) {
		writeErr(w, 400, "bad_pubkey", "malformed pubkey")
		return
	}
	f, err := os.Open(s.avatarPath(pubkey))
	if err != nil {
		writeErr(w, 404, "not_found", "no avatar")
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	io.Copy(w, f)
}

const postSelect = `
SELECT p.id, COALESCE(p.uid,''), p.parent_id, p.body, p.created_at, u.pubkey, u.username, u.display_name, u.avatar_updated_at,
  (SELECT COUNT(*) FROM likes l WHERE l.post_id=p.id),
  (SELECT COUNT(*) FROM dislikes d WHERE d.post_id=p.id),
  (SELECT COUNT(*) FROM posts c WHERE c.parent_id=p.id),
  EXISTS(SELECT 1 FROM likes l WHERE l.post_id=p.id AND l.pubkey=?1),
  EXISTS(SELECT 1 FROM dislikes d WHERE d.post_id=p.id AND d.pubkey=?1)
FROM posts p JOIN users u ON u.pubkey=p.author `

func scanPosts(rows *sql.Rows) ([]Post, error) {
	defer rows.Close()
	out := []Post{}
	for rows.Next() {
		var p Post
		var parent sql.NullInt64
		var avatarAt int64
		if err := rows.Scan(&p.ID, &p.UID, &parent, &p.Body, &p.CreatedAt, &p.Author.Pubkey, &p.Author.Username,
			&p.Author.DisplayName, &avatarAt, &p.Likes, &p.Dislikes, &p.Replies, &p.Liked, &p.Disliked); err != nil {
			return nil, err
		}
		if parent.Valid {
			p.ParentID = &parent.Int64
		}
		p.Author.AvatarURL = avatarURL(p.Author.Pubkey, avatarAt)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Server) postByID(id int64, viewer string) (*Post, error) {
	rows, err := s.db.Query(postSelect+`WHERE p.id=?`, viewer, id)
	if err != nil {
		return nil, err
	}
	ps, err := scanPosts(rows)
	if err != nil || len(ps) == 0 {
		return nil, err
	}
	return &ps[0], nil
}

func intParam(r *http.Request, name string, def int64) int64 {
	if v, err := strconv.ParseInt(r.URL.Query().Get(name), 10, 64); err == nil && v > 0 {
		return v
	}
	return def
}

// feed: top-level posts, newest first. tab=following limits to followed accounts (+ self).
func (s *Server) feed(w http.ResponseWriter, r *http.Request) {
	viewer := authedKey(r)
	before := intParam(r, "before", 1<<62)
	q := postSelect + `WHERE p.parent_id IS NULL AND p.parent_uid='' AND p.id < ? `
	args := []any{viewer, before}
	if r.URL.Query().Get("tab") == "following" {
		if viewer == "" {
			writeJSON(w, 200, []Post{})
			return
		}
		q += `AND (p.author=? OR p.author IN (SELECT followee FROM follows WHERE follower=?)) `
		args = append(args, viewer, viewer)
	}
	q += `ORDER BY p.id DESC LIMIT 30`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	ps, err := scanPosts(rows)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, ps)
}

// getPost returns the post, its ancestor chain, and direct+nested replies (flat, oldest first).
func (s *Server) getPost(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	viewer := authedKey(r)
	if err != nil {
		writeErr(w, 400, "bad_id", "bad id")
		return
	}
	p, err := s.postByID(id, viewer)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	if p == nil {
		writeErr(w, 404, "not_found", "no such post")
		return
	}
	ancestors := []Post{}
	for cur := p; cur.ParentID != nil && len(ancestors) < 50; {
		parent, err := s.postByID(*cur.ParentID, viewer)
		if err != nil || parent == nil {
			break
		}
		ancestors = append([]Post{*parent}, ancestors...)
		cur = parent
	}
	stale := false
	if home := s.remoteHomeOfPost(p.UID); p.UID != "" && home != "" && s.cfg.Federation {
		ctx, cancel := context.WithTimeout(r.Context(), 6*time.Second)
		stale = s.refreshThread(ctx, p.UID, home) != nil
		cancel()
	}
	rows, err := s.db.Query(postSelect+`WHERE p.parent_id=? ORDER BY p.created_at ASC, p.id ASC LIMIT 200`, viewer, id)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	replies, err := scanPosts(rows)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"post": p, "ancestors": ancestors, "replies": replies, "stale": stale})
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	viewer := authedKey(r)
	var pub string
	if s.db.QueryRow(`SELECT pubkey FROM users WHERE username=?`, r.PathValue("username")).Scan(&pub) != nil {
		writeErr(w, 404, "not_found", "no such user")
		return
	}
	up, err := s.userByKey(pub)
	if err != nil || up == nil {
		writeErr(w, 404, "not_found", "no such user")
		return
	}
	u := *up
	var followers, following, isFollowing int
	s.db.QueryRow(`SELECT COUNT(*) FROM follows WHERE followee=?`, u.Pubkey).Scan(&followers)
	s.db.QueryRow(`SELECT COUNT(*) FROM follows WHERE follower=?`, u.Pubkey).Scan(&following)
	s.db.QueryRow(`SELECT COUNT(*) FROM follows WHERE follower=? AND followee=?`, viewer, u.Pubkey).Scan(&isFollowing)
	before := intParam(r, "before", 1<<62)
	cond := `(p.parent_id IS NULL AND p.parent_uid='')`
	if r.URL.Query().Get("tab") == "replies" {
		cond = `(p.parent_id IS NOT NULL OR p.parent_uid<>'')`
	}
	rows, err := s.db.Query(postSelect+`WHERE p.author=? AND `+cond+` AND p.id < ? ORDER BY p.id DESC LIMIT 30`, viewer, u.Pubkey, before)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	ps, err := scanPosts(rows)
	if err != nil {
		writeErr(w, 500, "db", err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"user": u, "followers": followers, "following": following,
		"is_following": isFollowing > 0, "is_me": viewer == u.Pubkey, "posts": ps,
	})
}
