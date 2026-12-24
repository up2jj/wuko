package logging

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/up2jj/wuko/internal/syslog"
	"github.com/up2jj/wuko/plugin/sdk"
)

type systemWriter struct {
	mu            sync.Mutex
	tag, facility string
	resume        time.Time
}

func (w *systemWriter) Write(ctx context.Context, r sdk.LogRecord) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if time.Now().Before(w.resume) {
		return fmt.Errorf("syslog temporarily unavailable")
	}
	message := r.Message
	if len(r.Attrs) != 0 || r.WorkflowName != "" || r.InvocationID != "" {
		var buf strings.Builder
		rec, err := r.SlogRecord()
		if err != nil {
			return err
		}
		h := slog.NewTextHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(g []string, a slog.Attr) slog.Attr {
			if len(g) == 0 {
				return slog.Attr{}
			}
			return a
		}})
		if err = h.Handle(ctx, rec); err != nil {
			return err
		}
		message += " " + strings.TrimSpace(buf.String())
	}
	err := syslog.Write(ctx, w.tag, w.facility, r.Level, message)
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		w.resume = time.Now().Add(30 * time.Second)
	}
	return err
}

func (*systemWriter) Close(context.Context) error { return nil }
