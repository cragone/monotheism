package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Bundle is the wire shape for outbox pages, thread fetches and inbox pushes.
type Bundle struct {
	Profile  *Envelope  `json:"profile,omitempty"`
	Profiles []Envelope `json:"profiles,omitempty"`
	Events   []Envelope `json:"events"`
	Next     int64      `json:"next,omitempty"`
}

const outboxPage = 200

func decodeJSON(r *http.Request, v any) error {
	return json.NewDecoder(io.LimitReader(r.Body, 192<<10)).Decode(v)
}

func (s *Server) nodeHost(r *http.Request) string {
	if s.cfg.Host != "" {
		return s.cfg.Host
	}
	return strings.ToLower(r.Host)
}

func (s *Server) fedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /.well-known/spam-node", s.nodeInfo)
	if !s.cfg.Federation {
		return
	}
	mux.HandleFunc("GET /fed/v1/lookup", s.fedLookup)
	mux.HandleFunc("GET /fed/v1/users/{pubkey}", s.fedUser)
	mux.HandleFunc("GET /fed/v1/users/{pubkey}/outbox", s.fedOutbox)
	mux.HandleFunc("GET /fed/v1/posts/{uid}", s.fedPost)
	mux.HandleFunc("POST /fed/v1/inbox", s.fedInbox)
}

func (s *Server) nodeInfo(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{
		"host": s.nodeHost(r), "software": "spam", "version": 1,
		"federation": s.cfg.Federation, "single_user": s.cfg.OwnerPubkey != "",
	})
}

// ---- envelopes from rows -------------------------------------------------

func (s *Server) profileEnv(pub string) *Envelope {
	var e Envelope
	var username string
	var remote int
	err := s.db.QueryRow(`SELECT username,display_name,bio,home,seq,pts,sig,remote FROM users WHERE pubkey=?`, pub).
		Scan(&username, &e.DisplayName, &e.Bio, &e.Home, &e.Seq, &e.TS, &e.Sig, &remote)
	if err != nil || e.Sig == "" || e.Seq == 0 {
		return nil
	}
	e.Type, e.Author = "profile", pub
	e.Username = strings.TrimSuffix(username, "@"+e.Home)
	e.UID = e.computeUID()
	return &e
}

func (s *Server) queryPostEnvs(q string, args ...any) []Envelope {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Envelope
	for rows.Next() {
		e := Envelope{Type: "post"}
		if rows.Scan(&e.Author, &e.UID, &e.Target, &e.Body, &e.TS, &e.Sig) == nil {
			out = append(out, e)
		}
	}
	return out
}

func (s *Server) eventsFor(pub string, after int64) []Envelope {
	var evs []Envelope
	evs = append(evs, s.queryPostEnvs(`SELECT author,uid,parent_uid,body,created_at,sig FROM posts
		WHERE author=? AND uid IS NOT NULL AND created_at>=? ORDER BY created_at,id LIMIT ?`, pub, after, outboxPage)...)
	if rows, err := s.db.Query(`SELECT p.uid,l.ts,l.sig FROM likes l JOIN posts p ON p.id=l.post_id
		WHERE l.pubkey=? AND l.sig<>'' AND p.uid IS NOT NULL AND l.ts>=? ORDER BY l.ts LIMIT ?`, pub, after, outboxPage); err == nil {
		for rows.Next() {
			e := Envelope{Type: "like", Author: pub}
			if rows.Scan(&e.Target, &e.TS, &e.Sig) == nil {
				evs = append(evs, e)
			}
		}
		rows.Close()
	}
	if rows, err := s.db.Query(`SELECT p.uid,d.ts,d.sig FROM dislikes d JOIN posts p ON p.id=d.post_id
		WHERE d.pubkey=? AND d.sig<>'' AND p.uid IS NOT NULL AND d.ts>=? ORDER BY d.ts LIMIT ?`, pub, after, outboxPage); err == nil {
		for rows.Next() {
			e := Envelope{Type: "dislike", Author: pub}
			if rows.Scan(&e.Target, &e.TS, &e.Sig) == nil {
				evs = append(evs, e)
			}
		}
		rows.Close()
	}
	if rows, err := s.db.Query(`SELECT followee,ts,sig FROM follows WHERE follower=? AND sig<>'' AND ts>=? ORDER BY ts LIMIT ?`, pub, after, outboxPage); err == nil {
		for rows.Next() {
			e := Envelope{Type: "follow", Author: pub}
			if rows.Scan(&e.Target, &e.TS, &e.Sig) == nil {
				evs = append(evs, e)
			}
		}
		rows.Close()
	}
	if rows, err := s.db.Query(`SELECT uid,ts,sig FROM tombstones WHERE author=? AND ts>=? ORDER BY ts LIMIT ?`, pub, after, outboxPage); err == nil {
		for rows.Next() {
			e := Envelope{Type: "delete", Author: pub}
			if rows.Scan(&e.Target, &e.TS, &e.Sig) == nil {
				evs = append(evs, e)
			}
		}
		rows.Close()
	}
	for i := range evs {
		evs[i].UID = evs[i].computeUID()
	}
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].TS < evs[j].TS })
	if len(evs) > outboxPage {
		evs = evs[:outboxPage]
	}
	return evs
}

// ---- public federation endpoints ----------------------------------------

func (s *Server) fedLookup(w http.ResponseWriter, r *http.Request) {
	var pub string
	var remote int
	err := s.db.QueryRow(`SELECT pubkey,remote FROM users WHERE username=?`, r.URL.Query().Get("username")).Scan(&pub, &remote)
	if err != nil || remote != 0 {
		writeErr(w, 404, "not_found", "no such user on this node")
		return
	}
	pe := s.profileEnv(pub)
	if pe == nil {
		writeErr(w, 404, "unsigned", "profile not published yet")
		return
	}
	writeJSON(w, 200, Bundle{Profile: pe, Events: []Envelope{}})
}

func (s *Server) fedUser(w http.ResponseWriter, r *http.Request) {
	pe := s.profileEnv(r.PathValue("pubkey"))
	if pe == nil {
		writeErr(w, 404, "not_found", "unknown user")
		return
	}
	writeJSON(w, 200, Bundle{Profile: pe, Events: []Envelope{}})
}

func (s *Server) fedOutbox(w http.ResponseWriter, r *http.Request) {
	pub := r.PathValue("pubkey")
	u, err := s.userByKey(pub)
	if err != nil || u == nil || u.Remote {
		writeErr(w, 404, "not_found", "no such local user")
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	evs := s.eventsFor(pub, after)
	next := after
	if len(evs) > 0 {
		next = evs[len(evs)-1].TS
	}
	if evs == nil {
		evs = []Envelope{}
	}
	writeJSON(w, 200, Bundle{Profile: s.profileEnv(pub), Events: evs, Next: next})
}

func (s *Server) fedPost(w http.ResponseWriter, r *http.Request) {
	uid := r.PathValue("uid")
	if !isHex(uid, 64) {
		writeErr(w, 400, "bad_uid", "bad uid")
		return
	}
	posts := s.queryPostEnvs(`SELECT author,uid,parent_uid,body,created_at,sig FROM posts WHERE uid=?`, uid)
	if len(posts) == 0 {
		code := 404
		if s.tombstonedAny(uid) {
			code = 410
		}
		writeErr(w, code, "not_found", "no such post")
		return
	}
	replies := s.queryPostEnvs(`SELECT author,uid,parent_uid,body,created_at,sig FROM posts WHERE parent_uid=? AND uid IS NOT NULL ORDER BY created_at LIMIT 200`, uid)
	b := Bundle{Events: append(posts, replies...)}
	seen := map[string]bool{}
	for _, e := range b.Events {
		if !seen[e.Author] {
			seen[e.Author] = true
			if pe := s.profileEnv(e.Author); pe != nil {
				b.Profiles = append(b.Profiles, *pe)
			}
		}
	}
	writeJSON(w, 200, b)
}

func (s *Server) tombstonedAny(uid string) bool {
	var x string
	return s.db.QueryRow(`SELECT uid FROM tombstones WHERE uid=?`, uid).Scan(&x) == nil
}

// clientIP is the caller's address for rate limiting. Forwarding headers are
// only believed when TRUSTED_PROXY=1; otherwise anyone could spoof them to
// dodge limits.
func (s *Server) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		for _, h := range []string{"CF-Connecting-IP", "X-Forwarded-For"} {
			if v := strings.TrimSpace(strings.Split(r.Header.Get(h), ",")[0]); v != "" {
				return v
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// fedInbox accepts signed events pushed by other nodes. Everything is
// self-authenticating, so there's no node-level auth; we only accept events
// that concern us: replies/likes on our users' posts, follows of our users,
// and anything by remote users our users follow.
func (s *Server) fedInbox(w http.ResponseWriter, r *http.Request) {
	if !s.limiter.allow("inbox:"+s.clientIP(r), 120, time.Minute) {
		writeErr(w, 429, "slow_down", "too many deliveries")
		return
	}
	var b Bundle
	if err := decodeJSON(r, &b); err != nil || len(b.Events) > 50 || len(b.Profiles) > 20 {
		writeErr(w, 400, "bad_bundle", "invalid or oversized bundle")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	for i := range b.Profiles {
		s.learnProfile(ctx, &b.Profiles[i])
	}
	accepted, rejected := 0, 0
	for i := range b.Events {
		e := &b.Events[i]
		if e.Type == "profile" {
			if s.learnProfile(ctx, e) == nil {
				accepted++
			}
			continue
		}
		if e.Verify() != nil || !s.inboxWanted(e) {
			rejected++
			continue
		}
		if s.ingestEvent(e) != nil {
			rejected++
		} else {
			accepted++
		}
	}
	writeJSON(w, 200, map[string]int{"accepted": accepted, "rejected": rejected})
}

func (s *Server) exists(q string, args ...any) bool {
	var x int
	return s.db.QueryRow(q, args...).Scan(&x) == nil
}

func (s *Server) authorFollowedLocally(pub string) bool {
	return s.exists(`SELECT 1 FROM follows f JOIN users l ON l.pubkey=f.follower AND l.remote=0 WHERE f.followee=? LIMIT 1`, pub)
}

func (s *Server) postHostedHere(uid string) bool {
	return s.exists(`SELECT 1 FROM posts p JOIN users u ON u.pubkey=p.author WHERE p.uid=? AND u.remote=0`, uid)
}

func (s *Server) inboxWanted(e *Envelope) bool {
	switch e.Type {
	case "post":
		return (e.Target != "" && s.postHostedHere(e.Target)) || s.authorFollowedLocally(e.Author)
	case "like", "unlike", "dislike", "undislike":
		return s.postHostedHere(e.Target) || s.authorFollowedLocally(e.Author)
	case "delete":
		return s.exists(`SELECT 1 FROM posts WHERE uid=? AND author=?`, e.Target, e.Author)
	case "follow", "unfollow":
		return s.exists(`SELECT 1 FROM users WHERE pubkey=? AND remote=0`, e.Target)
	}
	return false
}

// ---- ingest ---------------------------------------------------------------

// ingestEvent applies a verified event authored by a *remote* user we know.
func (s *Server) ingestEvent(e *Envelope) *apiErr {
	if d := time.Until(time.Unix(e.TS, 0)); d > 10*time.Minute {
		return ae(400, "future", "event is from the future")
	}
	if !s.limiter.allow("ev:"+e.Author, 240, time.Minute) {
		return ae(429, "slow_down", "author is sending too much")
	}
	if s.cfg.BlockedKeys[e.Author] {
		return ae(403, "blocked", "author is blocked")
	}
	u, err := s.userByKey(e.Author)
	if err != nil || u == nil {
		return ae(400, "unknown_author", "author profile unknown")
	}
	if !u.Remote || s.cfg.Blocked[strings.ToLower(u.Home)] {
		return ae(403, "refused", "can't accept events for this author")
	}
	switch e.Type {
	case "post":
		_, aerr := s.storePost(e, false)
		return aerr
	case "like", "unlike":
		return s.storeLike(e, e.Type == "like")
	case "dislike", "undislike":
		return s.storeDislike(e, e.Type == "dislike")
	case "delete":
		return s.storeDelete(e)
	case "follow", "unfollow":
		return s.storeFollow(e, e.Type == "follow")
	}
	return ae(400, "bad_event", "unsupported event")
}

// learnProfile accepts a signed profile as a *hint*: we never trust the home
// it claims. We fetch the profile from that home node, which is the authority
// for its own namespace, and store what the home node serves.
func (s *Server) learnProfile(ctx context.Context, p *Envelope) error {
	if p.Type != "profile" || p.Verify() != nil || s.cfg.BlockedKeys[p.Author] {
		return errEnv
	}
	if ex, _ := s.userByKey(p.Author); ex != nil && ex.Seq >= p.Seq {
		return nil
	}
	var b Bundle
	if err := s.fedDo(ctx, "GET", p.Home, "/fed/v1/users/"+p.Author, nil, &b); err != nil {
		return err
	}
	if b.Profile == nil || b.Profile.Verify() != nil || b.Profile.Author != p.Author || b.Profile.Home != p.Home {
		return errEnv
	}
	if aerr := s.storeProfile(b.Profile, false, ""); aerr != nil {
		return aerr
	}
	return nil
}

// ---- outbound: pull -------------------------------------------------------

var pulling sync.Map

// pullUser fetches new events from a followed remote user's home node.
func (s *Server) pullUser(pub string) {
	if !s.cfg.Federation {
		return
	}
	if _, busy := pulling.LoadOrStore(pub, true); busy {
		return
	}
	defer pulling.Delete(pub)
	u, err := s.userByKey(pub)
	if err != nil || u == nil || !u.Remote {
		return
	}
	var cursor int64
	s.db.QueryRow(`SELECT cursor FROM remote_cursors WHERE pubkey=?`, pub).Scan(&cursor)
	for page := 0; page < 5; page++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		var b Bundle
		err := s.fedDo(ctx, "GET", u.Home, "/fed/v1/users/"+pub+"/outbox?after="+strconv.FormatInt(cursor, 10), nil, &b)
		if err != nil {
			s.noteFetch(pub, cursor, false)
			if st, ok := err.(*httpStatusErr); ok && st.code == 404 {
				s.checkMoved(ctx, u)
			}
			cancel()
			return
		}
		cancel()
		if b.Profile != nil && b.Profile.Verify() == nil && b.Profile.Author == pub && b.Profile.Home == u.Home {
			s.storeProfile(b.Profile, false, "")
		}
		for i := range b.Events {
			if b.Events[i].Author == pub && b.Events[i].Verify() == nil && b.Events[i].Type != "profile" {
				s.ingestEvent(&b.Events[i])
			}
		}
		cursor = b.Next
		s.noteFetch(pub, cursor, true)
		if len(b.Events) < outboxPage {
			return
		}
	}
}

func (s *Server) noteFetch(pub string, cursor int64, ok bool) {
	if ok {
		s.db.Exec(`INSERT INTO remote_cursors(pubkey,cursor,last_ok,fails) VALUES(?,?,?,0)
			ON CONFLICT(pubkey) DO UPDATE SET cursor=excluded.cursor,last_ok=excluded.last_ok,fails=0`, pub, cursor, time.Now().Unix())
	} else {
		s.db.Exec(`INSERT INTO remote_cursors(pubkey,cursor,fails) VALUES(?,?,1)
			ON CONFLICT(pubkey) DO UPDATE SET fails=fails+1`, pub, cursor)
	}
}

// checkMoved: the old home no longer serves an outbox. It may still serve the
// user's latest signed profile, which would name the new home.
func (s *Server) checkMoved(ctx context.Context, u *User) {
	var b Bundle
	if s.fedDo(ctx, "GET", u.Home, "/fed/v1/users/"+u.Pubkey, nil, &b) == nil && b.Profile != nil && b.Profile.Home != u.Home {
		s.learnProfile(ctx, b.Profile)
	}
}

func (s *Server) pollLoop() {
	for range time.Tick(s.cfg.PollEvery) {
		for _, pub := range s.followedRemote() {
			s.pullUser(pub)
		}
	}
}

func (s *Server) followedRemote() []string {
	rows, err := s.db.Query(`SELECT DISTINCT u.pubkey FROM follows f
		JOIN users u ON u.pubkey=f.followee AND u.remote=1
		JOIN users l ON l.pubkey=f.follower AND l.remote=0`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if rows.Scan(&p) == nil {
			out = append(out, p)
		}
	}
	return out
}

// refreshThread pulls the replies a post's home node knows about.
func (s *Server) refreshThread(ctx context.Context, uid, home string) error {
	var b Bundle
	if err := s.fedDo(ctx, "GET", home, "/fed/v1/posts/"+uid, nil, &b); err != nil {
		return err
	}
	for i := range b.Profiles {
		s.learnProfile(ctx, &b.Profiles[i])
	}
	for i := range b.Events {
		e := &b.Events[i]
		if e.Type == "post" && e.Verify() == nil {
			s.ingestEvent(e)
		}
	}
	return nil
}

// ---- outbound: push (delivery queue) --------------------------------------

func (s *Server) remoteHomeOfPost(uid string) string {
	var h string
	s.db.QueryRow(`SELECT u.home FROM posts p JOIN users u ON u.pubkey=p.author WHERE p.uid=? AND u.remote=1`, uid).Scan(&h)
	return h
}

func (s *Server) remoteHomeOfUser(pub string) string {
	var h string
	s.db.QueryRow(`SELECT home FROM users WHERE pubkey=? AND remote=1`, pub).Scan(&h)
	return h
}

func (s *Server) deleteRouteHost(e *Envelope) string {
	var parent string
	if s.db.QueryRow(`SELECT parent_uid FROM posts WHERE uid=? AND author=?`, e.Target, e.Author).Scan(&parent) != nil || parent == "" {
		return ""
	}
	return s.remoteHomeOfPost(parent)
}

// routeOut queues delivery of a just-applied local event to whichever remote
// node it concerns (reply/like -> the post's home, follow -> the user's home).
func (s *Server) routeOut(e *Envelope) {
	var host string
	switch e.Type {
	case "post":
		if e.Target != "" {
			host = s.remoteHomeOfPost(e.Target)
		}
	case "like", "unlike", "dislike", "undislike":
		host = s.remoteHomeOfPost(e.Target)
	case "follow", "unfollow":
		host = s.remoteHomeOfUser(e.Target)
	}
	s.enqueue(host, e)
}

func (s *Server) enqueue(host string, e *Envelope) {
	if !s.cfg.Federation || host == "" || s.validPeer(host) != nil {
		return
	}
	b := Bundle{Events: []Envelope{*e}}
	if pe := s.profileEnv(e.Author); pe != nil {
		b.Profiles = []Envelope{*pe}
	}
	payload, _ := json.Marshal(b)
	now := time.Now().Unix()
	s.db.Exec(`INSERT INTO deliveries(host,payload,next_at,created_at) VALUES(?,?,?,?)`, host, string(payload), now, now)
}

type delivery struct {
	id       int64
	host     string
	payload  string
	attempts int
}

func (s *Server) deliverLoop() {
	for range time.Tick(5 * time.Second) {
		s.deliverDue()
	}
}

func (s *Server) deliverDue() {
	rows, err := s.db.Query(`SELECT id,host,payload,attempts FROM deliveries WHERE next_at<=? ORDER BY id LIMIT 20`, time.Now().Unix())
	if err != nil {
		return
	}
	var due []delivery
	for rows.Next() {
		var d delivery
		if rows.Scan(&d.id, &d.host, &d.payload, &d.attempts) == nil {
			due = append(due, d)
		}
	}
	rows.Close() // single DB connection: finish reading before writing
	for _, d := range due {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		var raw json.RawMessage
		var b Bundle
		json.Unmarshal([]byte(d.payload), &b)
		err := s.fedDo(ctx, "POST", d.host, "/fed/v1/inbox", b, &raw)
		cancel()
		if err == nil {
			s.db.Exec(`DELETE FROM deliveries WHERE id=?`, d.id)
			continue
		}
		permanent := false
		if st, ok := err.(*httpStatusErr); ok && st.code >= 400 && st.code < 500 && st.code != 429 && st.code != 408 {
			permanent = true
		}
		if permanent || d.attempts+1 >= 10 {
			log.Printf("delivery %d to %s dropped: %v", d.id, d.host, err)
			s.db.Exec(`DELETE FROM deliveries WHERE id=?`, d.id)
			continue
		}
		backoff := 30 << d.attempts
		if backoff > 6*3600 {
			backoff = 6 * 3600
		}
		s.db.Exec(`UPDATE deliveries SET attempts=attempts+1,next_at=? WHERE id=?`, time.Now().Unix()+int64(backoff), d.id)
	}
}

// ---- local API: resolve handle, import ------------------------------------

func (s *Server) nodeAPI(w http.ResponseWriter, r *http.Request) { s.nodeInfo(w, r) }

func (s *Server) resolveHandle(w http.ResponseWriter, r *http.Request) {
	if authedKey(r) == "" {
		writeErr(w, 401, "auth_required", "sign in first")
		return
	}
	if !s.cfg.Federation {
		writeErr(w, 400, "no_federation", "this node isn't federated")
		return
	}
	if !s.limiter.allow("resolve:"+authedKey(r), 20, time.Minute) {
		writeErr(w, 429, "slow_down", "slow down")
		return
	}
	var in struct{ Handle string }
	if decodeJSON(r, &in) != nil {
		writeErr(w, 400, "bad_json", "invalid json")
		return
	}
	h := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(in.Handle), "@")))
	name, host, ok := strings.Cut(h, "@")
	if !ok || name == "" || host == "" {
		writeErr(w, 400, "bad_handle", "use the form name@node.example")
		return
	}
	if host == s.cfg.Host {
		var u User
		if s.db.QueryRow(`SELECT pubkey FROM users WHERE username=? AND remote=0`, name).Scan(&u.Pubkey) != nil {
			writeErr(w, 404, "not_found", "no such user")
			return
		}
		writeJSON(w, 200, map[string]string{"username": name})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var b Bundle
	if err := s.fedDo(ctx, "GET", host, "/fed/v1/lookup?username="+name, nil, &b); err != nil {
		writeErr(w, 502, "lookup_failed", "couldn't reach "+host+": "+err.Error())
		return
	}
	p := b.Profile
	if p == nil || p.Verify() != nil || p.Home != host || !strings.EqualFold(p.Username, name) {
		writeErr(w, 502, "bad_profile", "that node returned an invalid profile")
		return
	}
	if aerr := s.storeProfile(p, false, ""); aerr != nil {
		writeErr(w, aerr.Code, aerr.ID, aerr.Msg)
		return
	}
	s.pullUser(p.Author)
	writeJSON(w, 200, map[string]string{"username": p.Username + "@" + p.Home})
}

// importAccount pulls the caller's own history from their previous home node
// (while that node still hosts them) so this node becomes the home of their threads.
func (s *Server) importAccount(w http.ResponseWriter, r *http.Request) {
	u := s.requireUser(w, r)
	if u == nil {
		return
	}
	var in struct{ Host string }
	if decodeJSON(r, &in) != nil {
		writeErr(w, 400, "bad_json", "invalid json")
		return
	}
	host := strings.ToLower(strings.TrimSpace(in.Host))
	imported := 0
	var cursor int64
	for page := 0; page < 50; page++ {
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		var b Bundle
		err := s.fedDo(ctx, "GET", host, "/fed/v1/users/"+u.Pubkey+"/outbox?after="+strconv.FormatInt(cursor, 10), nil, &b)
		cancel()
		if err != nil {
			writeErr(w, 502, "import_failed", err.Error())
			return
		}
		for i := range b.Events {
			e := &b.Events[i]
			if e.Author != u.Pubkey || e.Verify() != nil {
				continue
			}
			var aerr *apiErr
			switch e.Type {
			case "post":
				_, aerr = s.storePost(e, true)
			case "like":
				aerr = s.storeLike(e, true)
			case "dislike":
				aerr = s.storeDislike(e, true)
			case "follow":
				aerr = s.storeFollow(e, true)
			case "delete":
				aerr = s.storeDelete(e)
			default:
				continue
			}
			if aerr == nil {
				imported++
			}
		}
		cursor = b.Next
		if len(b.Events) < outboxPage {
			break
		}
	}
	writeJSON(w, 200, map[string]int{"imported": imported})
}

var _ = sql.ErrNoRows
