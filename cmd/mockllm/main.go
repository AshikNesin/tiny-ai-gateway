// Command mockllm runs the fake provider used by tests and load tests.
//
//	go run ./cmd/mockllm -addr 127.0.0.1:9999
package main

import (
	"flag"
	"log"
	"net/http"

	"github.com/ashiknesin/tiny-ai-gateway/internal/mockllm"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9999", "listen address")
	flag.Parse()
	log.Printf("mockllm listening on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mockllm.New()))
}
