// Command fakexui runs the test 3X-UI over HTTP, for trying the installer
// on a test machine without a real panel:
//
//	go run ./tools/fakexui -listen 127.0.0.1:2053
//
// Any token, username or password is accepted.
package main

import (
	"flag"
	"io"
	"log"
	"net/http"
	"strings"

	"relay/internal/fakexui"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:2053", "address")
	flag.Parse()
	panel := fakexui.New()
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/login") || strings.HasSuffix(r.URL.Path, "/csrf-token") {
			w.Write([]byte(`{"success":true,"obj":"x"}`))
			return
		}
		resp, err := panel.RoundTrip(r)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})
	log.Printf("fake 3X-UI on http://%s/", *listen)
	log.Fatal(http.ListenAndServe(*listen, h))
}
