package openrouter

import orsdk "github.com/OpenRouterTeam/go-sdk"

// newClient is an OpenRouter client; an empty endpoint is OpenRouter's.
func newClient(apiKey, endpoint string) *orsdk.OpenRouter {
	opts := []orsdk.SDKOption{orsdk.WithSecurity(apiKey)}
	if endpoint != "" {
		opts = append(opts, orsdk.WithServerURL(endpoint))
	}
	return orsdk.New(opts...)
}

// JSON schema keywords of the tool parameters.
const (
	schemaType       = "type"
	schemaObject     = "object"
	schemaProperties = "properties"
	schemaRequired   = "required"
)
