// Package tls issues server certificates for local workflow steps.
package tls

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/up2jj/wuko/step"
)

const (
	directoryPrefix = "wuko-tls-"
	certFilename    = "cert.pem"
	keyFilename     = "key.pem"
	caFilename      = "ca.pem"
)

type Config struct {
	Hosts     []string `yaml:"hosts,omitempty"`
	Validity  string   `yaml:"validity,omitempty"`
	Directory string   `yaml:"directory,omitempty"`
}

type Runner struct {
	config Config
}

func Register(registry *step.Registry) error {
	return registry.RegisterDefinition("tls", step.Registration{
		Builder: New,
		Config:  Config{},
		Outputs: step.ClosedOutputs("cert_file", "key_file", "ca_file"),
	})
}

func New(raw map[string]any) (step.Runner, error) {
	var config Config
	hosts, provided := raw["hosts"]
	if provided && step.ConfigKnown(raw, "hosts") {
		if err := step.CheckBindingType(Config{}, []string{"hosts"}, hosts); err != nil {
			return nil, err
		}
	}
	if err := step.DecodeConfig(raw, &config); err != nil {
		return nil, err
	}
	if !provided {
		config.Hosts = []string{"localhost", "127.0.0.1", "::1"}
	}
	if _, err := parseHosts(config.Hosts, true); err != nil {
		return nil, err
	}
	if _, provided := raw["validity"]; !provided {
		config.Validity = defaultValidity.String()
	} else if step.ConfigKnown(raw, "validity") && !strings.Contains(config.Validity, "{{") {
		if _, err := parseValidity(config.Validity); err != nil {
			return nil, err
		}
	}
	// An empty path must not silently fall back to temporary files.
	if _, provided := raw["directory"]; provided && step.ConfigKnown(raw, "directory") && strings.TrimSpace(config.Directory) == "" {
		return nil, fmt.Errorf("directory must not be empty")
	}
	return &Runner{config: config}, nil
}

func parseValidity(value string) (time.Duration, error) {
	validity, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("validity must be a duration such as 720h: %w", err)
	}
	if validity < minimumValidity {
		return 0, fmt.Errorf("validity must be at least %s, got %s", minimumValidity, value)
	}
	return validity, nil
}

func (runner *Runner) Run(ctx context.Context, request step.Request) (step.Result, error) {
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}
	names, err := parseHosts(runner.config.Hosts, false)
	if err != nil {
		return step.Result{}, err
	}
	validity, err := parseValidity(runner.config.Validity)
	if err != nil {
		return step.Result{}, err
	}
	if runner.config.Directory != "" {
		directory := runner.config.Directory
		if !filepath.IsAbs(directory) {
			directory = filepath.Join(request.RunDir, directory)
		}
		directory, err = filepath.Abs(directory)
		if err != nil {
			return step.Result{}, fmt.Errorf("resolving TLS directory: %w", err)
		}
		if err := ensureStored(ctx, directory, names, validity, time.Now()); err != nil {
			return step.Result{}, err
		}
		return certificateResult(directory), nil
	}
	material, err := issueCertificate(names, validity, time.Now())
	if err != nil {
		return step.Result{}, err
	}
	if err := ctx.Err(); err != nil {
		return step.Result{}, err
	}

	tempRoot, err := filepath.Abs(os.TempDir())
	if err != nil {
		return step.Result{}, fmt.Errorf("resolving temporary directory: %w", err)
	}
	directory, err := os.MkdirTemp(tempRoot, directoryPrefix+"*")
	if err != nil {
		return step.Result{}, fmt.Errorf("creating TLS directory: %w", err)
	}
	if err := writeMaterial(ctx, directory, material); err != nil {
		return step.Result{}, err
	}
	return certificateResult(directory), nil
}

func certificateResult(directory string) step.Result {
	return step.Result{Outputs: map[string]any{
		"cert_file": filepath.Join(directory, certFilename),
		"key_file":  filepath.Join(directory, keyFilename),
		"ca_file":   filepath.Join(directory, caFilename),
	}}
}

// writeMaterial takes ownership of a temporary directory until all files have been written.
func writeMaterial(ctx context.Context, directory string, material certificateMaterial) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, removeDirectory(directory))
		}
	}()
	files := []struct {
		name string
		data []byte
	}{
		{certFilename, material.certPEM},
		{caFilename, material.caPEM},
		{keyFilename, material.keyPEM},
	}
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(directory, file.name), file.data, 0o600); err != nil {
			return fmt.Errorf("writing TLS %s: %w", file.name, err)
		}
	}
	return ctx.Err()
}

func (runner *Runner) Cleanup(_ context.Context, result step.Result) error {
	if runner.config.Directory != "" {
		return nil // Stored certificates outlive the workflow.
	}
	keyPath, _ := result.Outputs["key_file"].(string)
	directory := filepath.Dir(keyPath)
	if !filepath.IsAbs(keyPath) || filepath.Base(keyPath) != keyFilename ||
		!strings.HasPrefix(filepath.Base(directory), directoryPrefix) {
		return fmt.Errorf("TLS result has no managed key file")
	}
	return removeDirectory(directory)
}

func removeDirectory(directory string) error {
	if err := os.RemoveAll(directory); err != nil {
		return fmt.Errorf("removing TLS directory %s: %w", directory, err)
	}
	return nil
}
