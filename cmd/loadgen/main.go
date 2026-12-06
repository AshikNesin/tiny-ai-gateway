// Command loadgen sends chat requests at a fixed rate and reports latency
// percentiles. It is "open loop": requests start on schedule whether or
// not earlier ones finished, the way real traffic arrives, so a slow
// server cannot hide its slowness by slowing the test down
// (learn/12-testing-and-benchmarks.md).
//
//	go run ./cmd/loadgen -url http://localhost:8080 -key tgw_... -model mock_tokens50 -rate 200 -duration 20s
package main

import (
	"bufio"
	"flag"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type result struct {
	ttft, total time.Duration
	err         string
}

func main() {
	url := flag.String("url", "http://127.0.0.1:8080", "gateway base URL")
	path := flag.String("path", "/v1/chat/completions", "request path")
	key := flag.String("key", os.Getenv("TINYGW_KEY"), "virtual key (TINYGW_KEY)")
	model := flag.String("model", "mock_tokens50", "model or route")
	rate := flag.Int("rate", 100, "requests per second")
	dur := flag.Duration("duration", 10*time.Second, "test length")
	stream := flag.Bool("stream", true, "stream responses")
	flag.Parse()

	body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"Say something."}]}`, *model, *stream)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 4096}}
	var mu sync.Mutex
	var results []result
	var wg sync.WaitGroup

	tick := time.NewTicker(time.Second / time.Duration(*rate))
	stop := time.After(*dur)
	start := time.Now()
loop:
	for {
		select {
		case <-stop:
			break loop
		case <-tick.C:
			wg.Go(func() {
				r := one(client, *url+*path, *key, body)
				mu.Lock()
				results = append(results, r)
				mu.Unlock()
			})
		}
	}
	tick.Stop()
	wg.Wait()
	elapsed := time.Since(start)

	var ttfts, totals []time.Duration
	errs := map[string]int{}
	for _, r := range results {
		if r.err != "" {
			errs[r.err]++
			continue
		}
		ttfts = append(ttfts, r.ttft)
		totals = append(totals, r.total)
	}
	fmt.Printf("requests %d in %v (%.0f/s), ok %d, errors %d\n", len(results), elapsed.Round(time.Millisecond),
		float64(len(results))/elapsed.Seconds(), len(totals), len(results)-len(totals))
	for e, n := range errs {
		fmt.Printf("  %5d  %s\n", n, e)
	}
	report("time to first byte", ttfts)
	report("total", totals)
}

func one(c *http.Client, url, key, body string) result {
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	t0 := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return result{err: "transport: " + err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return result{err: "status " + resp.Status}
	}
	br := bufio.NewReader(resp.Body)
	var ttft time.Duration
	for {
		line, err := br.ReadSlice('\n')
		if ttft == 0 && len(line) > 0 {
			ttft = time.Since(t0)
		}
		if err != nil {
			break
		}
	}
	return result{ttft: ttft, total: time.Since(t0)}
}

func report(name string, d []time.Duration) {
	if len(d) == 0 {
		return
	}
	slices.Sort(d)
	p := func(q float64) time.Duration {
		return d[min(int(q*float64(len(d))), len(d)-1)].Round(10 * time.Microsecond)
	}
	fmt.Printf("%-20s p50 %-10v p90 %-10v p99 %-10v max %v\n", name, p(.5), p(.9), p(.99), d[len(d)-1].Round(10*time.Microsecond))
}
