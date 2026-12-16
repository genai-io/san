// Package plugin loads, installs, and enables plugin bundles that
// contribute skills, subagent definitions, slash commands, MCP servers,
// hooks, and env vars to the host application.
package plugin

import "context"

// Options holds all dependencies for initialization.
type Options struct {
	CWD string
}

// Initialize loads plugins into the package-level *Registry.
func Initialize(ctx context.Context, opts Options) error {
	return defaultRegistry.Load(ctx, opts.CWD)
}

// Default returns the package-level *Registry. The registry is
// initialized at package load (empty) and populated by Initialize().
func Default() *Registry {
	return defaultRegistry
}
