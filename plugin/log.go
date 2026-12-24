package plugin

import (
	"context"
	"fmt"

	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/workflow"
)

// PrepareLog validates a handler against its declared plugin and binds the
// opener to that plugin, even when a nested workflow inherits it.
func (m *Manager) PrepareLog(ctx context.Context, kind string, with map[string]any) (func(context.Context) (sdk.LogHandlerSession, error), error) {
	ns, err := namespaceForType(kind)
	if err != nil {
		return nil, err
	}
	if err = m.requireDeclaration(ctx, ns); err != nil {
		return nil, err
	}
	if err = m.configureSources(workflow.ResolvedPluginsFromContext(ctx)); err != nil {
		return nil, err
	}
	p, err := m.load(ctx, ns)
	if err != nil {
		return nil, err
	}
	for _, d := range p.initialized.LogHandlers {
		if d.Type != kind {
			continue
		}
		if with == nil {
			with = map[string]any{}
		}
		params := map[string]any{"type": kind, "with": with}
		if err = p.client.call(ctx, "log.validate", params, &struct{}{}, nil); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// A plugin rejection can quote private configuration values.
			return nil, fmt.Errorf("plugin rejected configuration for %s", kind)
		}
		return func(ctx context.Context) (sdk.LogHandlerSession, error) {
			if err := p.start(ctx); err != nil {
				return nil, err
			}
			var res struct{ Session string }
			if err := p.client.call(ctx, "log.open", params, &res, nil); err != nil {
				return nil, err
			}
			if res.Session == "" {
				return nil, fmt.Errorf("empty log session")
			}
			return &logSession{p.client, res.Session}, nil
		}, nil
	}
	return nil, fmt.Errorf("plugin %q does not declare v5 log handler %q", ns, kind)
}

type logSession struct {
	client *client
	id     string
}

func (s *logSession) Write(ctx context.Context, r sdk.LogRecord) error {
	return s.client.call(ctx, "log.write", map[string]any{"session": s.id, "record": r}, &struct{}{}, nil)
}

func (s *logSession) Close(ctx context.Context) error {
	return s.client.call(ctx, "log.close", map[string]string{"session": s.id}, &struct{}{}, nil)
}
