package mockllm

import "testing"

func TestParseOptions(t *testing.T) {
	o := ParseOptions("mock_fail429_retryafter2_tokens5_tps10_ttft30_stall3_tool")
	if o.Fail != 429 || o.RetryAfter != 2 || o.Tokens != 5 || o.TPS != 10 || o.TTFT.Milliseconds() != 30 || o.Stall != 3 || !o.Tool || o.Trunc != -1 {
		t.Fatalf("%+v", o)
	}
	if o := ParseOptions("mock_failpct25"); o.FailPct != 25 || o.Fail != 0 {
		t.Fatalf("%+v", o)
	}
}
