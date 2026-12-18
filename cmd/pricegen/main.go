// Command pricegen rebuilds the price list built into the gateway
// (internal/pricing/models.json) from models.dev. Run it with
// `make prices` and commit the result. A model models.dev no longer
// lists keeps the price it had in the file being replaced (ADR-0042).
//
//	pricegen                      download from models.dev
//	pricegen -in api.json         read a file downloaded before
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/ashiknesin/tiny-ai-gateway/internal/pricing"
)

func main() {
	url := flag.String("url", pricing.DefaultURL, "catalog to download")
	in := flag.String("in", "", "read the catalog from this file instead of downloading it")
	out := flag.String("out", "internal/pricing/models.json", "file to write")
	flag.Parse()
	if err := run(*url, *in, *out); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(url, in, out string) error {
	var t *pricing.Table
	var err error
	if in != "" {
		data, rerr := os.ReadFile(in)
		if rerr != nil {
			return rerr
		}
		t, err = pricing.Parse(data)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		t, err = pricing.Download(ctx, &http.Client{}, url)
	}
	if err != nil {
		return err
	}
	kept := 0
	if data, err := os.ReadFile(out); err == nil {
		old, err := pricing.Parse(data)
		if err != nil {
			return fmt.Errorf("%s: %w", out, err)
		}
		kept = t.Keep(old)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.WriteFile(out, t.Encode(), 0o644); err != nil {
		return err
	}
	fmt.Printf("wrote %d prices to %s (%d kept from the old file: models.dev no longer lists them)\n", t.Len(), out, kept)
	return nil
}
