package server

import (
	"net/http"
)

func (s *Server) archive(w http.ResponseWriter, r *http.Request) {
	who := s.identity(r)
	if !who.LoggedIn {
		problem(w, 401, "原始資料需要登入")
		return
	}
	videos, e := s.Store.records()
	if e != nil {
		problem(w, 500, "無法讀取資料庫")
		return
	}
	out := []Object{}
	for _, v := range videos {
		files := s.files(str(v["id"]), who.Writer)
		if len(files) > 0 {
			out = append(out, Object{"id": v["id"], "title": v["title"], "files": files})
		}
	}
	respond(w, 200, Object{"videos": out})
}
