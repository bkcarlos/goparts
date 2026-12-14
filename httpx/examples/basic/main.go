package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/bkcarlos/goparts/httpx"
)

type createUser struct {
	Name string `json:"name"`
}

func main() {
	responder := httpx.NewErrorResponder(httpx.ErrorConfig{})
	mux := http.NewServeMux()
	mux.HandleFunc("/users", func(w http.ResponseWriter, r *http.Request) {
		var in createUser
		if err := httpx.DecodeJSON(w, r, &in, httpx.MaxBytes(4096)); err != nil {
			responder.Write(w, r, err)
			return
		}
		page, err := httpx.ParsePage(r, httpx.PageConfig{})
		if err != nil {
			responder.Write(w, r, err)
			return
		}
		_ = httpx.WriteJSON(w, http.StatusCreated, map[string]any{"name": in.Name, "offset": page.Offset})
	})

	for _, body := range []string{`{"name":"ann"}`, `{"name":"ann","admin":true}`} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/users", strings.NewReader(body)))
		fmt.Println(rec.Code, strings.TrimSpace(rec.Body.String()))
	}
}
