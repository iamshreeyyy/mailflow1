package main

import (
	"embed"
	"net/http"
	"strings"
)

//go:embed demo/index.html demo/demo.css demo/demo.js review/index.html review/review.css review/review.js review/evidence/*.json
var demoFiles embed.FS

func registerDemo(mux *http.ServeMux) {
	for route, file := range map[string]string{
		"GET /{$}":                  "demo/index.html",
		"GET /demo-assets/demo.css": "demo/demo.css",
		"GET /demo-assets/demo.js":  "demo/demo.js",
		"GET /review/{$}":           "review/index.html",
		"GET /review/review.css":    "review/review.css",
		"GET /review/review.js":     "review/review.js",
	} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			serveDemoFile(w, r, file)
		})
	}
	mux.HandleFunc("GET /review/evidence/{file}", func(w http.ResponseWriter, r *http.Request) {
		file := r.PathValue("file")
		if strings.ContainsAny(file, `/\`) || !strings.HasSuffix(file, ".json") {
			http.NotFound(w, r)
			return
		}
		serveDemoFile(w, r, "review/evidence/"+file)
	})
}

func serveDemoFile(w http.ResponseWriter, r *http.Request, file string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFileFS(w, r, demoFiles, file)
}
