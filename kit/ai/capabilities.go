package ai

import "regexp"

// ModelCapabilities says which attachments a model accepts.
type ModelCapabilities struct {
	NativeDocuments bool // PDFs and other documents
	NativeImages    bool
}

// CapabilityRule maps model ids matching Test to Capabilities.
type CapabilityRule struct {
	Test         *regexp.Regexp
	Capabilities ModelCapabilities
}

var (
	allTrue    = ModelCapabilities{NativeDocuments: true, NativeImages: true}
	imagesOnly = ModelCapabilities{NativeImages: true}
	noneCaps   = ModelCapabilities{}
)

// defaultRules: first match wins, case-insensitive (groot's capabilities.ts).
var defaultRules = []CapabilityRule{
	{regexp.MustCompile(`(?i)gemini`), allTrue},
	{regexp.MustCompile(`(?i)claude|anthropic`), allTrue},
	{regexp.MustCompile(`(?i)gpt-oss`), noneCaps},
	{regexp.MustCompile(`(?i)gpt-4o|gpt-4\.1|gpt-5|openai/`), allTrue},
	{regexp.MustCompile(`(?i)qwen[\w.-]*-vl|glm-[\w.]*v\b`), imagesOnly},
	{regexp.MustCompile(`(?i)glm|deepseek|qwen|minimax|mimo`), noneCaps},
	{regexp.MustCompile(`(?i)cline-pass|clinepass|kimi`), imagesOnly},
}

// GetModelCapabilities looks up what attachments a model accepts from its
// id; extra rules are checked first. An unknown model accepts images only.
func GetModelCapabilities(modelID string, extra ...CapabilityRule) ModelCapabilities {
	for _, rules := range [][]CapabilityRule{extra, defaultRules} {
		for _, r := range rules {
			if r.Test.MatchString(modelID) {
				return r.Capabilities
			}
		}
	}
	return imagesOnly
}

// effortRules: the highest reasoning effort per model family; "" means the
// model takes no effort control.
var effortRules = []struct {
	test *regexp.Regexp
	max  string
}{
	{regexp.MustCompile(`(?i)kimi-k3`), "max"},
	{regexp.MustCompile(`(?i)deepseek-v4|glm-5\.2|qwen3\.8`), "xhigh"},
	{regexp.MustCompile(`(?i)kimi-k2|qwen3\.7|mimo|minimax`), ""},
}

// MaxReasoningEffort is the highest reasoning_effort modelID accepts, or ""
// when it takes none. Unknown models: "high".
func MaxReasoningEffort(modelID string) string {
	for _, r := range effortRules {
		if r.test.MatchString(modelID) {
			return r.max
		}
	}
	return "high"
}

var effortOrder = map[string]int{"minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// ClampReasoningEffort caps requested at MaxReasoningEffort(modelID), or
// returns "" when the model takes no effort control.
func ClampReasoningEffort(modelID, requested string) string {
	max := MaxReasoningEffort(modelID)
	if max == "" {
		return ""
	}
	if effortOrder[requested] > effortOrder[max] {
		return max
	}
	return requested
}
