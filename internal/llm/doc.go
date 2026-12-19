// Package llm speaks to LLM providers: the canonical request and response
// types, the two client formats (OpenAI chat completions, Anthropic
// messages), the three provider wire formats (OpenAI-compatible, Anthropic,
// Gemini), the SSE reader, and the HTTP client with its SSRF guard and
// timeout watchdog. It knows nothing about keys, routes or the database.
package llm
