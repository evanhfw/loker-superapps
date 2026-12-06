package worker

// Delivery during the transition, ported from loker-dashboard/action_runner.py.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"loker/internal/service"
	"loker/internal/store"
)

const (
	msgLimit    = 4050
	sendTimeout = 180 * time.Second
)

// Sender delivers a message to Evan.
type Sender interface {
	Send(ctx context.Context, text string) error
}

type hermesSend struct {
	bin     string
	targets []string
}

// senderFromEnv returns nil unless LOKER_TELEGRAM=on.
func senderFromEnv() Sender {
	if os.Getenv("LOKER_TELEGRAM") != "on" {
		return nil
	}
	var targets []string
	for _, k := range []string{"LOKER_TG_PRIMARY", "LOKER_TG_FALLBACK"} {
		if v := os.Getenv(k); v != "" {
			targets = append(targets, v)
		}
	}
	return hermesSend{cmp.Or(os.Getenv("LOKER_HERMES_BIN"), "hermes"), targets}
}

// Send runs `hermes send` per part, trying the targets in order.
func (h hermesSend) Send(ctx context.Context, text string) error {
	parts := split(text, msgLimit)
	for i, body := range parts {
		if len(parts) > 1 {
			body = fmt.Sprintf("(%d/%d)\n%s", i+1, len(parts), body)
		}
		if err := h.part(ctx, body); err != nil {
			return fmt.Errorf("part %d/%d: %w", i+1, len(parts), err)
		}
	}
	return nil
}

func (h hermesSend) part(ctx context.Context, body string) error {
	f, err := os.CreateTemp("", "loker-msg-*.txt")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(body)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	var failures []error
	for _, target := range h.targets {
		call, cancel := context.WithTimeout(ctx, sendTimeout)
		cmd := exec.CommandContext(call, "/usr/bin/env", "HERMES_HOME="+os.Getenv("LOKER_HERMES_HOME"), h.bin, "send", "--to", target, "--file", f.Name(), "--json")
		out, err := cmd.Output()
		cancel()
		var res struct {
			Success bool `json:"success"`
		}
		_ = json.Unmarshal(out, &res) // unreadable output counts as no success
		if err == nil && res.Success {
			return nil
		}
		failures = append(failures, fmt.Errorf("send to %s: success=%t: %v", target, res.Success, err))
	}
	return errors.Join(failures...)
}

// split cuts at line breaks into parts of at most limit characters; a single longer
// line stays whole, as in the old runner.
func split(text string, limit int) []string {
	if utf8.RuneCountInString(text) <= limit {
		return []string{text}
	}
	var parts []string
	cur := ""
	for _, line := range strings.Split(text, "\n") {
		switch {
		case cur != "" && utf8.RuneCountInString(cur)+utf8.RuneCountInString(line)+1 > limit:
			parts = append(parts, cur)
			cur = line
		case cur != "":
			cur += "\n" + line
		default:
			cur = line
		}
	}
	if cur != "" {
		parts = append(parts, cur)
	}
	return parts
}

// compose is the Telegram text of a finished action run.
func compose(a store.Action, p service.ActionPayload) string {
	short, header := "cl", "Cover letter - dari dashboard loker"
	if a.Kind == service.KindWriteCV {
		short, header = "cv", "Tune CV - dari dashboard loker"
	}
	if a.Status == service.ActionError {
		return fmt.Sprintf("⚠️ Aksi dashboard (%s) gagal disiapkan untuk lowongan ini. Coba lagi dari dashboard. (ref: %s)", short, a.ID)
	}
	c := p.Candidate
	lines := []string{"🎯 " + header, "", fmt.Sprintf("📌 %s @ %s", cmp.Or(c.Title, "?"), cmp.Or(c.Company, "?"))}
	if meta := slices.DeleteFunc([]string{c.Location, c.WorkType, c.Salary}, func(s string) bool { return s == "" }); len(meta) > 0 {
		lines = append(lines, strings.Join(meta, " · "))
	}
	if p.URL != "" {
		lines = append(lines, p.URL)
	}
	lines = append(lines, "", strings.TrimSpace(p.Proposal), "", `Balas "ACC" (plus koreksi kalau ada) di chat ini, nanti aku kerjakan file-nya.`)
	return strings.Join(lines, "\n")
}
