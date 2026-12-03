package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Identity struct {
	Email    string `json:"email"`
	Writer   bool   `json:"can_write"`
	CSRF     string `json:"csrf_token,omitempty"`
	LoggedIn bool   `json:"authenticated"`
}

func (s *Server) identity(r *http.Request) Identity {
	who := Identity{}
	c, e := r.Cookie("puma_session")
	if e != nil {
		return who
	}
	e = s.Store.DB.QueryRow("SELECT email,csrf FROM sessions WHERE token=? AND expires>?", digest([]byte(c.Value)), now()).Scan(&who.Email, &who.CSRF)
	if e != nil {
		return Identity{}
	}
	who.LoggedIn = true
	for _, email := range s.Config.WriteEmails {
		if strings.EqualFold(strings.TrimSpace(email), who.Email) {
			who.Writer = true
		}
	}
	return who
}
func (s *Server) writer(w http.ResponseWriter, r *http.Request) bool {
	who := s.identity(r)
	if who.Email == "" {
		problem(w, 401, "請先登入")
		return false
	}
	if !who.Writer {
		problem(w, 403, "此操作限管理員")
		return false
	}
	if r.Method != "GET" && r.Method != "HEAD" {
		if r.Header.Get("Origin") != s.Config.PublicURL || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(who.CSRF)) != 1 {
			problem(w, 403, "請重新整理頁面後再操作")
			return false
		}
	}
	return true
}
func (s *Server) cookie(w http.ResponseWriter, name, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: age, HttpOnly: true, Secure: strings.HasPrefix(s.Config.PublicURL, "https://"), SameSite: http.SameSiteLaxMode})
}
func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	who := s.identity(r)
	respond(w, 200, Object{"user": who, "authenticated": who.LoggedIn, "can_write": who.Writer, "csrf_token": who.CSRF, "login_available": s.Config.GoogleID != "" && s.Config.GoogleSecret != "", "public_read": s.Config.PublicRead})
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	who := s.identity(r)
	if who.Email == "" || r.Header.Get("Origin") != s.Config.PublicURL || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(who.CSRF)) != 1 {
		problem(w, 403, "登出驗證失敗")
		return
	}
	c, _ := r.Cookie("puma_session")
	s.Store.DB.Exec("DELETE FROM sessions WHERE token=?", digest([]byte(c.Value)))
	s.cookie(w, "puma_session", "", -1)
	respond(w, 200, Object{"ok": true})
}
func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.Config.GoogleID == "" || s.Config.GoogleSecret == "" {
		problem(w, 503, "尚未設定 Google 登入")
		return
	}
	state, verifier := secret(), secret()
	s.Store.DB.Exec("CREATE TABLE IF NOT EXISTS oauth_states(state TEXT PRIMARY KEY,verifier TEXT NOT NULL,expires TEXT NOT NULL)")
	s.Store.mu.Lock()
	_, e := s.Store.DB.Exec("INSERT INTO oauth_states VALUES(?,?,?)", digest([]byte(state)), verifier, future(10*time.Minute))
	s.Store.DB.Exec("DELETE FROM oauth_states WHERE expires<?", now())
	s.Store.DB.Exec("DELETE FROM sessions WHERE expires<?", now())
	s.Store.mu.Unlock()
	if e != nil {
		problem(w, 500, "無法建立登入狀態")
		return
	}
	s.cookie(w, "puma_oauth", state, 600)
	hash := digestBytes([]byte(verifier))
	q := url.Values{"client_id": {s.Config.GoogleID}, "redirect_uri": {s.Config.PublicURL + "/auth/google/callback"}, "response_type": {"code"}, "scope": {"openid email profile"}, "state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash)}, "code_challenge_method": {"S256"}}
	http.Redirect(w, r, "https://accounts.google.com/o/oauth2/v2/auth?"+q.Encode(), http.StatusFound)
}
func digestBytes(b []byte) []byte { h := sha256.Sum256(b); return h[:] }
func (s *Server) callback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	c, e := r.Cookie("puma_oauth")
	if e != nil || state == "" || subtle.ConstantTimeCompare([]byte(c.Value), []byte(state)) != 1 {
		problem(w, 400, "登入狀態不符")
		return
	}
	s.cookie(w, "puma_oauth", "", -1)
	var verifier string
	s.Store.mu.Lock()
	e = s.Store.DB.QueryRow("SELECT verifier FROM oauth_states WHERE state=? AND expires>?", digest([]byte(state)), now()).Scan(&verifier)
	if e == nil {
		_, e = s.Store.DB.Exec("DELETE FROM oauth_states WHERE state=?", digest([]byte(state)))
	}
	s.Store.mu.Unlock()
	if e != nil {
		problem(w, 400, "登入已過期，請重試")
		return
	}
	form := url.Values{"code": {r.URL.Query().Get("code")}, "client_id": {s.Config.GoogleID}, "client_secret": {s.Config.GoogleSecret}, "redirect_uri": {s.Config.PublicURL + "/auth/google/callback"}, "grant_type": {"authorization_code"}, "code_verifier": {verifier}}
	response, e := s.client.PostForm("https://oauth2.googleapis.com/token", form)
	if e != nil {
		problem(w, 502, "Google 登入暫時無法連線")
		return
	}
	defer response.Body.Close()
	var token struct {
		AccessToken string `json:"access_token"`
	}
	e = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&token)
	if e != nil || response.StatusCode != 200 || token.AccessToken == "" {
		problem(w, 401, "Google 登入未完成")
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "GET", "https://openidconnect.googleapis.com/v1/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	user, e := s.client.Do(req)
	if e != nil {
		problem(w, 502, "無法核對 Google 身分")
		return
	}
	defer user.Body.Close()
	var profile struct {
		Sub, Email string
		Verified   bool `json:"email_verified"`
	}
	e = json.NewDecoder(io.LimitReader(user.Body, 1<<20)).Decode(&profile)
	if e != nil || user.StatusCode != 200 || profile.Sub == "" || profile.Email == "" || !profile.Verified {
		problem(w, 401, "需要已驗證的 Google 信箱")
		return
	}
	session, csrf := secret(), secret()
	_, e = s.Store.DB.Exec("INSERT INTO sessions VALUES(?,?,?,?)", digest([]byte(session)), strings.ToLower(profile.Email), csrf, future(12*time.Hour))
	if e != nil {
		problem(w, 500, "無法建立工作階段")
		return
	}
	s.cookie(w, "puma_session", session, 12*3600)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
