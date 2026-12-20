package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"glassbox/lib"
)

// Manifest is a tool's sandbox profile (spec section 8). The gateway only runs tools that have one.
type Manifest struct {
	Tool       string   `yaml:"tool"`
	Image      string   `yaml:"image"`
	Runtime    string   `yaml:"runtime"`
	Network    []string `yaml:"network"`
	Filesystem string   `yaml:"filesystem"`
	Secrets    []string `yaml:"secrets"`
	TimeoutS   int      `yaml:"timeout_s"`
	MemoryMB   int      `yaml:"memory_mb"`
	// LogAllowed is whether an ALLOWED call of this tool is written to the public log (and the API's audit table). Left out it is true, which is the rule:
	// every action an agent takes is a signed record. A tool that only reads, and is called on a timer to look for work (approval.pending), sets it false, or its
	// polling would fill the log with records nobody reads. It changes nothing else: every check still runs, and a call that is DENIED is always recorded.
	LogAllowed *bool `yaml:"log_allowed"`
}

func (m Manifest) logsAllowedCalls() bool { return m.LogAllowed == nil || *m.LogAllowed }

func LoadManifests(dir string) (map[string]Manifest, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	out := map[string]Manifest{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var m Manifest
		if err := yaml.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if m.Tool == "" || !strings.Contains(m.Tool, ".") {
			return nil, fmt.Errorf("%s: tool must look like server.operation", p)
		}
		if m.TimeoutS <= 0 || m.TimeoutS > 120 {
			m.TimeoutS = 30
		}
		out[m.Tool] = m
	}
	return out, nil
}

// Call is one authorised tool invocation.
type Call struct {
	Tool     string
	Args     json.RawMessage
	Manifest Manifest
	Secrets  map[string]string // only the secrets the manifest declares

	// Verified is set by the gateway, and only by it, after its checks pass; it is never decoded
	// from the agent's arguments. For treasury.pay it holds the approval the gateway verified
	// against the rules key and the delegation the call is made under.
	Verified Verified
}

// Verified carries values the gateway established itself. A tool must prefer these to anything in
// Call.Args: the agent controls Args, not this.
type Verified struct {
	Approval     *lib.Approval
	DelegationID string
	// The delegation's rolling cap, from its token, so the API can enforce it under its lock when the payout is
	// reserved (the gateway's own check reads the running total in a separate call).
	PeriodCapCents, PeriodSecs int64
}

// Runner executes an authorised call. The production runner starts the manifest's pinned image
// under gVisor (runsc) with no network beyond Manifest.Network, a read-only root, the memory cap
// and the timeout. BuiltinRunner runs vetted in-process tools and enforces the timeout and the
// secret scoping, but not process isolation.
type Runner interface {
	Run(ctx context.Context, c Call) (json.RawMessage, error)
}

type ToolFunc func(ctx context.Context, c Call) (any, error)

type BuiltinRunner struct{ tools map[string]ToolFunc }

func NewBuiltinRunner(tools map[string]ToolFunc) *BuiltinRunner { return &BuiltinRunner{tools} }

func (b *BuiltinRunner) Run(ctx context.Context, c Call) (json.RawMessage, error) {
	fn, ok := b.tools[c.Tool]
	if !ok {
		return nil, fmt.Errorf("no implementation for tool %s", c.Tool)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.Manifest.TimeoutS)*time.Second)
	defer cancel()
	type result struct {
		v   any
		err error
	}
	ch := make(chan result, 1)
	go func() { v, err := fn(ctx, c); ch <- result{v, err} }()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		return json.Marshal(r.v)
	case <-ctx.Done():
		return nil, fmt.Errorf("tool %s timed out after %ds", c.Tool, c.Manifest.TimeoutS)
	}
}

// secretsFor returns only the declared secrets, read from GLASSBOX_SECRET_<NAME>.
func secretsFor(m Manifest) map[string]string {
	out := map[string]string{}
	for _, name := range m.Secrets {
		out[name] = os.Getenv("GLASSBOX_SECRET_" + strings.ToUpper(name))
	}
	return out
}
