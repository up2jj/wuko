package cmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/up2jj/wuko/engine"
	"github.com/up2jj/wuko/internal/steptest"
	"github.com/up2jj/wuko/plugin/plugintest"
	"github.com/up2jj/wuko/plugin/sdk"
	"github.com/up2jj/wuko/step"
	"github.com/up2jj/wuko/workflow"
)

func TestTLSWorkflowWithPluginAndHTTP(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		host      string
		wrongCA   bool
		cancel    bool
		wantError string
	}{
		{name: "verified HTTPS", host: "127.0.0.1"},
		{name: "wrong CA", host: "127.0.0.1", wrongCA: true, wantError: "certificate signed by unknown authority"},
		{name: "wrong server IP", host: "127.0.0.2", wantError: "certificate is valid for 127.0.0.2, not 127.0.0.1"},
		{name: "cancelled run", host: "127.0.0.1", cancel: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			var observedFiles []string
			registry := steptest.Registry(t, map[string]step.Builder{
				"observe_tls": func(raw map[string]any) (step.Runner, error) {
					return steptest.RunnerFunc(func(context.Context, step.Request) (step.Result, error) {
						for _, field := range []string{"cert_file", "key_file", "ca_file"} {
							path, _ := raw[field].(string)
							if _, err := os.Stat(path); err != nil {
								return step.Result{}, fmt.Errorf("reading %s in finally: %w", field, err)
							}
							observedFiles = append(observedFiles, path)
						}
						return step.Result{}, nil
					}), nil
				},
				"cancel_run": func(map[string]any) (step.Runner, error) {
					return steptest.RunnerFunc(func(ctx context.Context, _ step.Request) (step.Result, error) {
						cancel()
						return step.Result{}, ctx.Err()
					}), nil
				},
			})
			if err := registerBuiltinSteps(registry); err != nil {
				t.Fatal(err)
			}
			served, err := sdk.New("tlsfixture")
			if err != nil {
				t.Fatal(err)
			}
			err = sdk.RegisterStep(served, "serve", sdk.StepHandler[tlsServerConfig]{
				Service: func(context.Context, sdk.ServiceRequest[tlsServerConfig]) (sdk.Service, error) {
					return sdk.Service{Kind: "tls_fixture"}, nil
				},
				Run: runTLSServer,
			}, sdk.WithOutputSchema(sdk.Object(map[string]sdk.OutputSchema{"url": sdk.Scalar()})))
			if err != nil {
				t.Fatal(err)
			}
			plugintest.Install(plugintest.Connect(t, served), registry, nil)

			definition := steptest.Definition(t, "tls-workflow",
				workflow.Step{ID: "tls", Type: "tls", With: map[string]any{"hosts": map[string]any{"expr": "[vars.host]"}}},
				workflow.Step{ID: "api", Type: "tlsfixture.serve", With: map[string]any{
					"cert_file": "{{ .steps.tls.cert_file }}",
					"key_file":  "{{ .steps.tls.key_file }}",
				}},
			)
			definition.Vars = map[string]any{"host": tt.host}
			definition.Finally = []workflow.Step{{ID: "observe", Type: "observe_tls", With: map[string]any{
				"cert_file": "{{ .steps.tls.cert_file }}",
				"key_file":  "{{ .steps.tls.key_file }}",
				"ca_file":   "{{ .steps.tls.ca_file }}",
			}}}

			caFile := "{{ .steps.tls.ca_file }}"
			if tt.wrongCA {
				definition.Steps = append(definition.Steps, workflow.Step{ID: "other_tls", Type: "tls"})
				caFile = "{{ .steps.other_tls.ca_file }}"
			}
			if tt.cancel {
				definition.Steps = append(definition.Steps, workflow.Step{ID: "cancel", Type: "cancel_run"})
			} else {
				definition.Steps = append(definition.Steps, workflow.Step{ID: "check", Type: "http", With: map[string]any{
					"url":          "{{ .steps.api.url }}",
					"root_ca_file": caFile,
				}})
			}

			state, err := engine.New(registry).Run(ctx, definition, engine.Options{Stdout: io.Discard, Stderr: io.Discard})
			switch {
			case tt.cancel:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Run() error = %v, want context.Canceled", err)
				}
			case tt.wantError != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("Run() error = %v, want %q", err, tt.wantError)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if body := state.Steps["check"].(map[string]any)["body"]; body != "TLS works" {
					t.Fatalf("HTTP body = %q", body)
				}
			}
			if len(observedFiles) != 3 {
				t.Fatalf("finally saw TLS files %v, want three", observedFiles)
			}
			if _, err := os.Stat(filepath.Dir(observedFiles[0])); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("TLS directory remains after Run(): %v", err)
			}
		})
	}
}

type tlsServerConfig struct {
	CertFile string `json:"cert_file"`
	KeyFile  string `json:"key_file"`
}

func runTLSServer(ctx context.Context, request sdk.RunRequest[tlsServerConfig]) (sdk.Result, error) {
	pair, err := tls.LoadX509KeyPair(request.Config.CertFile, request.Config.KeyFile)
	if err != nil {
		return sdk.Result{}, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return sdk.Result{}, err
	}
	server := &httptest.Server{
		Listener: listener,
		TLS:      &tls.Config{Certificates: []tls.Certificate{pair}},
		Config: &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, "TLS works")
			}),
			ErrorLog: log.New(io.Discard, "", 0),
		},
	}
	server.StartTLS()
	defer server.Close()
	if err := request.Ready(sdk.Result{Outputs: map[string]any{"url": server.URL}}); err != nil {
		return sdk.Result{}, err
	}
	<-ctx.Done()
	return sdk.Result{}, nil
}
