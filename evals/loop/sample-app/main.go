package main

import (
	"fmt"
	"net/http"
	"os"
)

func Greeting(name string) string {
	if name == "" {
		return "Hello, Takt!"
	}
	return fmt.Sprintf("Hello, %s!", name)
}

func main() {
	addr := ":18089"
	if a := os.Getenv("ADDR"); a != "" {
		addr = a
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "<!doctype html><html><body><h1 id=\"title\">%s</h1></body></html>", Greeting(r.URL.Query().Get("name")))
	})
	_ = http.ListenAndServe(addr, nil)
}
