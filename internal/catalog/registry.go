package catalog

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/dvargas1/forge/internal/model"
)

// ParamSpec describes one parameter of an integration type (used by CLI help and future v1.5 UI).
type ParamSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description"`
}

// DestinationLookup resolves a Destination by Forge name.
type DestinationLookup func(name string) (*model.Destination, bool)

// RenderContext provides state required when rendering an integration to River.
type RenderContext struct {
	LookupDestination DestinationLookup
}

// IntegrationType defines a registered catalog integration.
type IntegrationType interface {
	Name() string
	Description() string
	Schema() []ParamSpec
	Validate(params json.RawMessage, lookup DestinationLookup) error
	ReferencedDestinations(params json.RawMessage) ([]string, error)
	Render(integ model.Integration, ctx RenderContext) (string, error)
}

// Registry holds all registered integration types.
type Registry struct {
	types map[string]IntegrationType
}

// NewRegistry creates an empty Registry.
func NewRegistry() *Registry {
	return &Registry{types: make(map[string]IntegrationType)}
}

// DefaultRegistry returns a Registry populated with all v1 catalog integration types.
func DefaultRegistry() *Registry {
	r := NewRegistry()
	r.Register(&HostMetricsType{})
	r.Register(&MetricsScrapeType{})
	r.Register(&LogsType{})
	r.Register(&OTLPReceiverType{})
	return r
}

// Register adds or replaces an integration type in the registry.
func (r *Registry) Register(t IntegrationType) {
	r.types[t.Name()] = t
}

// Get retrieves an integration type by name.
func (r *Registry) Get(name string) (IntegrationType, bool) {
	t, ok := r.types[name]
	return t, ok
}

// List returns all registered integration types sorted by name.
func (r *Registry) List() []IntegrationType {
	names := make([]string, 0, len(r.types))
	for k := range r.types {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]IntegrationType, 0, len(names))
	for _, k := range names {
		out = append(out, r.types[k])
	}
	return out
}

// River formatting helpers shared across catalog renderers.
func quoteRiver(s string) string {
	return strconv.Quote(s)
}

func formatStringSlice(items []string) string {
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = quoteRiver(s)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func writeStringMap(b *strings.Builder, indent string, m map[string]string) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s%s = %s,\n", indent, quoteRiver(k), quoteRiver(m[k]))
	}
}

func decodeStrict(raw json.RawMessage, target any) error {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("invalid integration parameters: %w", err)
	}
	return nil
}

func requireDestination(name string, lookup DestinationLookup, allowed ...model.DestinationType) (*model.Destination, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("destination is required")
	}
	d, ok := lookup(name)
	if !ok {
		return nil, fmt.Errorf("destination %q not found", name)
	}
	for _, t := range allowed {
		if d.Type == t {
			return d, nil
		}
	}
	want := make([]string, len(allowed))
	for i, t := range allowed {
		want[i] = string(t)
	}
	return nil, fmt.Errorf("destination %q has type %q, expected %s", name, d.Type, strings.Join(want, " or "))
}
