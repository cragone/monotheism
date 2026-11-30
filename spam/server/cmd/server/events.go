package main

import (
	"database/sql"
	"net/http"
	"strings"
	"time"
)

type apiErr struct {
	Code    int
	ID, Msg string
}

func (e *apiErr) Error() string           { return e.Msg }
func ae(code int, id, msg string) *apiErr { return &apiErr{code, id, msg} }

const maxSkew2 = 5 * time.Minute

func (s *Server) tombstoned(uid, author string) bool {
	var a string
	if s.db.QueryRow(`SELECT author FROM tombstones WHERE uid=?`, uid).Scan(&a) != nil {
		return false
	}
	return a == author
}

func (s *Server) postIDByUID(uid string) (int64, bool) {
	var id int64
	err := s.db.QueryRow(`SELECT id FROM posts WHERE uid=?`, uid).Scan(&id)
	return id, err == nil
}

// ---- profile -------------------------------------------------------------

// storeProfile applies a verified profile envelope.
//   - local: authenticated author on this node. First call claims the username;
//     later calls edit display name / bio; a profile whose home is another node
//     is a *move* (this node keeps the account as a remote cache entry).
//   - remote: learned from another node; stored as "username@home".
//
// users.pts keeps the signed timestamp so the envelope can be re-served
// byte-exact (and still verify) from the stored columns.
func (s *Server) storeProfile(e *Envelope, local bool, host string) *apiErr {
	existing, err := s.userByKey(e.Author)
	if err != nil {
		return ae(500, "db", err.Error())
	}
	if local {
		if s.cfg.OwnerPubkey != "" && e.Author != s.cfg.OwnerPubkey {
			return ae(403, "single_user_node", "this node belongs to one person")
		}
		if existing == nil {
			if e.Home != host {
				return ae(400, "bad_home", "profile home must be this node ("+host+")")
			}
			_, err = s.db.Exec(`INSERT INTO users(pubkey,username,display_name,bio,created_at,home,seq,sig,remote,pts) VALUES(?,?,?,?,?,?,?,?,0,?)`,
				e.Author, e.Username, e.DisplayName, e.Bio, e.TS, e.Home, e.Seq, e.Sig, e.TS)
			if err != nil {
				return ae(409, "username_taken", "that username is taken")
			}
			return nil
		}
		if existing.Remote {
			return ae(409, "moved", "this account has moved to "+existing.Home)
		}
		if e.Seq <= existing.Seq {
			return ae(409, "stale", "profile is out of date")
		}
		if !strings.EqualFold(e.Username, existing.Username) {
			return ae(400, "username_fixed", "usernames can't be changed")
		}
		if e.Home != host { // move away: keep the account as a remote cache entry
			if err := s.validPeer(e.Home); err != nil {
				return ae(400, "bad_home", err.Error())
			}
			_, err = s.db.Exec(`UPDATE users SET display_name=?,bio=?,home=?,seq=?,sig=?,pts=?,remote=1,username=? WHERE pubkey=?`,
				e.DisplayName, e.Bio, e.Home, e.Seq, e.Sig, e.TS, existing.Username+"@"+e.Home, e.Author)
		} else {
			_, err = s.db.Exec(`UPDATE users SET display_name=?,bio=?,seq=?,sig=?,pts=? WHERE pubkey=?`,
				e.DisplayName, e.Bio, e.Seq, e.Sig, e.TS, e.Author)
		}
		if err != nil {
			return ae(500, "db", err.Error())
		}
		return nil
	}
	// remote
	if s.cfg.BlockedKeys[e.Author] {
		return ae(403, "blocked", "author is blocked")
	}
	if err := s.validPeer(e.Home); err != nil {
		return ae(400, "bad_home", err.Error())
	}
	handle := e.Username + "@" + e.Home
	switch {
	case existing == nil:
		if _, err = s.db.Exec(`INSERT INTO users(pubkey,username,display_name,bio,created_at,home,seq,sig,remote,pts) VALUES(?,?,?,?,?,?,?,?,1,?)`,
			e.Author, handle, e.DisplayName, e.Bio, e.TS, e.Home, e.Seq, e.Sig, e.TS); err != nil {
			return ae(409, "username_taken", "handle already known for another key")
		}
	case e.Seq > existing.Seq:
		// a remote cache entry, or a local user whose own key says they moved away
		if _, err = s.db.Exec(`UPDATE users SET display_name=?,bio=?,home=?,seq=?,sig=?,pts=?,remote=1,username=? WHERE pubkey=?`,
			e.DisplayName, e.Bio, e.Home, e.Seq, e.Sig, e.TS, handle, e.Author); err != nil {
			return ae(500, "db", err.Error())
		}
	}
	return nil
}

// ---- post ----------------------------------------------------------------

func (s *Server) storePost(e *Envelope, local bool) (int64, *apiErr) {
	if s.tombstoned(e.UID, e.Author) {
		return 0, ae(410, "deleted", "that post was deleted")
	}
	if id, ok := s.postIDByUID(e.UID); ok {
		return id, nil
	}
	u, err := s.userByKey(e.Author)
	if err != nil {
		return 0, ae(500, "db", err.Error())
	}
	if u == nil {
		if local {
			return 0, ae(403, "no_profile", "pick a username first")
		}
		return 0, ae(400, "unknown_author", "author profile unknown")
	}
	var parentID sql.NullInt64
	if e.Target != "" {
		if id, ok := s.postIDByUID(e.Target); ok {
			parentID = sql.NullInt64{Int64: id, Valid: true}
		} else if local {
			return 0, ae(404, "no_parent", "post you're replying to doesn't exist")
		}
	}
	res, err := s.db.Exec(`INSERT INTO posts(author,parent_id,parent_uid,body,created_at,uid,sig) VALUES(?,?,?,?,?,?,?)`,
		e.Author, parentID, e.Target, e.Body, e.TS, e.UID, e.Sig)
	if err != nil {
		return 0, ae(500, "db", err.Error())
	}
	id, _ := res.LastInsertId()
	// replies that arrived before their parent now get attached
	s.db.Exec(`UPDATE posts SET parent_id=? WHERE parent_uid=? AND parent_id IS NULL`, id, e.UID)
	return id, nil
}

// ---- like / delete / follow ---------------------------------------------

func (s *Server) storeLike(e *Envelope, on bool) *apiErr {
	return s.storeReaction(e, "likes", "dislikes", on)
}

func (s *Server) storeDislike(e *Envelope, on bool) *apiErr {
	return s.storeReaction(e, "dislikes", "likes", on)
}

// storeReaction records (on) or removes a like/dislike. Likes and dislikes are
// counted separately, but one person holds at most one of them per post: the
// newer event wins, whatever order federation delivers them in. table/other are
// fixed names from the callers above, never user input.
func (s *Server) storeReaction(e *Envelope, table, other string, on bool) *apiErr {
	id, ok := s.postIDByUID(e.Target)
	if !ok {
		return ae(404, "not_found", "no such post")
	}
	var err error
	if on {
		if s.exists(`SELECT 1 FROM `+other+` WHERE post_id=? AND pubkey=? AND ts>?`, id, e.Author, e.TS) {
			return nil // superseded by a newer opposite reaction
		}
		if _, err = s.db.Exec(`DELETE FROM `+other+` WHERE post_id=? AND pubkey=? AND ts<=?`, id, e.Author, e.TS); err == nil {
			_, err = s.db.Exec(`INSERT OR IGNORE INTO `+table+`(post_id,pubkey,sig,ts) VALUES(?,?,?,?)`, id, e.Author, e.Sig, e.TS)
		}
	} else {
		_, err = s.db.Exec(`DELETE FROM `+table+` WHERE post_id=? AND pubkey=? AND ts<=?`, id, e.Author, e.TS)
	}
	if err != nil {
		return ae(500, "db", err.Error())
	}
	return nil
}

func (s *Server) storeDelete(e *Envelope) *apiErr {
	var author string
	err := s.db.QueryRow(`SELECT author FROM posts WHERE uid=?`, e.Target).Scan(&author)
	if err == nil && author != e.Author {
		return ae(403, "not_yours", "you can only delete your own posts")
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO tombstones(uid,author,ts,sig) VALUES(?,?,?,?)`, e.Target, e.Author, e.TS, e.Sig); err != nil {
		return ae(500, "db", err.Error())
	}
	s.db.Exec(`DELETE FROM posts WHERE uid=? AND author=?`, e.Target, e.Author)
	return nil
}

func (s *Server) storeFollow(e *Envelope, on bool) *apiErr {
	var x string
	if s.db.QueryRow(`SELECT pubkey FROM users WHERE pubkey=?`, e.Target).Scan(&x) != nil {
		return ae(404, "not_found", "no such user")
	}
	var err error
	if on {
		_, err = s.db.Exec(`INSERT OR REPLACE INTO follows(follower,followee,sig,ts) VALUES(?,?,?,?)`, e.Author, e.Target, e.Sig, e.TS)
	} else {
		_, err = s.db.Exec(`DELETE FROM follows WHERE follower=? AND followee=?`, e.Author, e.Target)
	}
	if err != nil {
		return ae(500, "db", err.Error())
	}
	return nil
}

// ---- local writes (POST /api/events) --------------------------------------

func (s *Server) postEvent(w http.ResponseWriter, r *http.Request) {
	k := authedKey(r)
	if k == "" {
		writeErr(w, 401, "auth_required", "sign the request with your account key")
		return
	}
	var e Envelope
	if err := decodeJSON(r, &e); err != nil {
		writeErr(w, 400, "bad_json", "invalid json")
		return
	}
	if e.Author != k {
		writeErr(w, 403, "author_mismatch", "event author must be the signing account")
		return
	}
	if err := e.Verify(); err != nil {
		writeErr(w, 400, "bad_event", "event failed verification")
		return
	}
	if d := time.Since(time.Unix(e.TS, 0)); d > maxSkew2 || d < -maxSkew2 {
		writeErr(w, 400, "stale", "event timestamp out of range")
		return
	}
	res, aerr := s.applyLocal(&e, s.nodeHost(r), s.clientIP(r))
	if aerr != nil {
		writeErr(w, aerr.Code, aerr.ID, aerr.Msg)
		return
	}
	s.routeOut(&e)
	writeJSON(w, 200, res)
}

func (s *Server) applyLocal(e *Envelope, host, ip string) (any, *apiErr) {
	if s.cfg.BlockedKeys[e.Author] {
		return nil, ae(403, "blocked", "this account is blocked on this node")
	}
	if e.Type != "profile" {
		u, err := s.userByKey(e.Author)
		if err != nil {
			return nil, ae(500, "db", err.Error())
		}
		if u == nil || u.Remote {
			return nil, ae(403, "no_profile", "pick a username first")
		}
	}
	switch e.Type {
	case "profile":
		if u, _ := s.userByKey(e.Author); u == nil && !s.limiter.allow("signup:"+ip, 10, time.Hour) {
			return nil, ae(429, "slow_down", "too many new accounts from this address")
		}
		if aerr := s.storeProfile(e, true, host); aerr != nil {
			return nil, aerr
		}
		u, _ := s.userByKey(e.Author)
		return map[string]any{"pubkey": e.Author, "user": u}, nil
	case "post":
		if !s.limiter.allow(e.Author, 12, time.Minute) {
			return nil, ae(429, "slow_down", "easy on the spam")
		}
		id, aerr := s.storePost(e, true)
		if aerr != nil {
			return nil, aerr
		}
		p, _ := s.postByID(id, e.Author)
		return p, nil
	case "like", "unlike", "dislike", "undislike":
		var aerr *apiErr
		if e.Type == "like" || e.Type == "unlike" {
			aerr = s.storeLike(e, e.Type == "like")
		} else {
			aerr = s.storeDislike(e, e.Type == "dislike")
		}
		if aerr != nil {
			return nil, aerr
		}
		id, _ := s.postIDByUID(e.Target)
		p, _ := s.postByID(id, e.Author)
		return p, nil
	case "delete":
		host := s.deleteRouteHost(e)
		if aerr := s.storeDelete(e); aerr != nil {
			return nil, aerr
		}
		s.enqueue(host, e)
		return map[string]bool{"ok": true}, nil
	case "follow", "unfollow":
		if aerr := s.storeFollow(e, e.Type == "follow"); aerr != nil {
			return nil, aerr
		}
		if e.Type == "follow" {
			go s.pullUser(e.Target)
		}
		return map[string]bool{"is_following": e.Type == "follow"}, nil
	}
	return nil, ae(400, "bad_event", "unknown event type")
}
