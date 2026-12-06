package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var clientAreas = []string{"sessions", "jobs", "watch", "app", "doc", "notify", "action"}

type clientRun func(ctx context.Context, c *client, args []string, flags map[string]string) ([]byte, error)

type clientCommand struct {
	name  string // words after "lokerctl"
	args  string // positional arguments, space separated
	flags []string
	run   clientRun
}

// boolFlags take no value; every other flag takes one.
var boolFlags = []string{"new", "due", "proposed"}

// listing reads a list; the flags are its query.
func listing(path string) clientRun {
	return func(ctx context.Context, c *client, _ []string, f map[string]string) ([]byte, error) {
		q := url.Values{}
		for name, value := range f {
			q.Set(name, value)
		}
		return c.list(ctx, path, q)
	}
}

func showing(path string) clientRun {
	return func(ctx context.Context, c *client, a []string, _ map[string]string) ([]byte, error) {
		return c.do(ctx, http.MethodGet, path+url.PathEscape(a[0]), nil, "")
	}
}

// act is a versioned command on the resource named by the first argument; the flags are its body.
func act(path, suffix string) clientRun {
	return func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		var body any
		if len(f) > 0 {
			body = f
		}
		return c.command(ctx, path+url.PathEscape(a[0]), suffix, body)
	}
}

var clientCommands = []clientCommand{
	{"sessions list", "", nil, listing("/sessions")},
	{"sessions show", "id", nil, showing("/sessions/")},
	{"sessions ingest", "", nil, func(ctx context.Context, c *client, _ []string, _ map[string]string) ([]byte, error) {
		return c.do(ctx, http.MethodPost, "/sessions:ingest", nil, "")
	}},

	{"jobs list", "", []string{"new", "session", "verdict", "triage", "q"}, func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		if _, ok := f["new"]; ok { // new: not triaged yet
			if _, ok := f["triage"]; ok {
				return nil, errors.New("use --new or --triage, not both")
			}
			delete(f, "new")
			f["triage"] = "none"
		}
		return listing("/jobs")(ctx, c, a, f)
	}},
	{"jobs show", "id", nil, showing("/jobs/")},
	{"jobs triage", "id save|reject", []string{"reason"}, func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		f["decision"] = a[1]
		return c.command(ctx, "/jobs/"+url.PathEscape(a[0]), ":triage", f)
	}},
	{"jobs untriage", "id", nil, act("/jobs/", ":untriage")},

	{"watch list", "", []string{"due", "status"}, listing("/watch-items")},
	{"watch show", "id", nil, showing("/watch-items/")},
	{"watch add", "", []string{"company", "role", "job-id", "url", "type", "location", "salary-text", "deadline", "deadline-note", "how-to-apply", "why-fit", "gap", "gates", "flow"},
		func(ctx context.Context, c *client, _ []string, f map[string]string) ([]byte, error) {
			body := map[string]string{}
			for name, value := range f {
				body[strings.ReplaceAll(name, "-", "_")] = value
			}
			return c.do(ctx, http.MethodPost, "/watch-items", body, "")
		}},
	{"watch done", "id", []string{"note"}, act("/watch-items/", ":done")},
	{"watch skip", "id", []string{"note"}, act("/watch-items/", ":skip")},
	{"watch reopen", "id", nil, act("/watch-items/", ":reopen")},
	{"watch snooze", "id Nd|YYYY-MM-DD", nil, func(ctx context.Context, c *client, a []string, _ map[string]string) ([]byte, error) {
		until, err := snoozeDate(a[1], time.Now())
		if err != nil {
			return nil, err
		}
		return c.command(ctx, "/watch-items/"+url.PathEscape(a[0]), ":snooze", map[string]string{"until": until})
	}},
	{"watch unsnooze", "id", nil, act("/watch-items/", ":unsnooze")},
	{"watch convert", "id", nil, act("/watch-items/", ":convert")},
	{"watch unconvert", "id", nil, act("/watch-items/", ":unconvert")},

	{"app list", "", nil, listing("/applications")},
	{"app show", "id", nil, showing("/applications/")},
	{"app step advance", "id", nil, act("/applications/", "/steps:advance")},
	{"app step set", "id step-id", nil, func(ctx context.Context, c *client, a []string, _ map[string]string) ([]byte, error) {
		return c.command(ctx, "/applications/"+url.PathEscape(a[0]), "/steps:set-current", map[string]string{"step_id": a[1]})
	}},
	{"app note", "id text", nil, func(ctx context.Context, c *client, a []string, _ map[string]string) ([]byte, error) {
		return c.do(ctx, http.MethodPost, "/applications/"+url.PathEscape(a[0])+"/notes", map[string]string{"body": a[1]}, "")
	}},
	{"app mark-sent", "id", nil, act("/applications/", ":mark-sent")}, // records that Evan sent it
	{"app archive", "id", nil, act("/applications/", ":archive")},
	{"app unarchive", "id", nil, act("/applications/", ":unarchive")},

	{"doc link", "app-id", []string{"cv", "cover-letter", "path", "status"}, func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		cv, letter := f["cv"], f["cover-letter"]
		if (cv == "") == (letter == "") {
			return nil, errors.New("give exactly one of --cv <resume-id> or --cover-letter <resume-id>")
		}
		body := map[string]string{"kind": "cv", "resume_id": cv}
		if letter != "" {
			body["kind"], body["resume_id"] = "cover_letter", letter
		}
		if v := f["path"]; v != "" {
			body["source_path"] = v
		}
		if v := f["status"]; v != "" {
			body["status"] = v
		}
		return c.do(ctx, http.MethodPost, "/applications/"+url.PathEscape(a[0])+"/documents", body, "")
	}},

	{"notify", "text", []string{"ref"}, func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		f["body"] = a[0]
		return c.do(ctx, http.MethodPost, "/notifications", f, "")
	}},

	{"action request", "kind", []string{"ref"}, func(ctx context.Context, c *client, a []string, f map[string]string) ([]byte, error) {
		f["kind"] = a[0]
		return c.do(ctx, http.MethodPost, "/actions", f, "")
	}},
	{"action list", "", []string{"proposed"}, func(ctx context.Context, c *client, _ []string, f map[string]string) ([]byte, error) {
		q := url.Values{}
		if _, ok := f["proposed"]; ok {
			q.Set("status", "proposed")
		}
		return c.list(ctx, "/actions", q)
	}},
	{"action approve", "id", nil, decide(":approve")}, // records the decision only
	{"action reject", "id", nil, decide(":reject")},
}

// decide approves or rejects an action, given by id or legacy id. There is no
// GET /actions/{id}, so the version comes from the list.
func decide(suffix string) clientRun {
	return func(ctx context.Context, c *client, a []string, _ map[string]string) ([]byte, error) {
		b, err := c.do(ctx, http.MethodGet, "/actions", nil, "")
		if err != nil {
			return nil, err
		}
		var all struct {
			Items []struct {
				ID       string
				LegacyID string `json:"legacy_id"`
				Version  int64
			}
		}
		if err := json.Unmarshal(b, &all); err != nil {
			return nil, fmt.Errorf("GET /actions: %w", err)
		}
		for _, x := range all.Items {
			if x.ID == a[0] || x.LegacyID == a[0] {
				return c.do(ctx, http.MethodPost, "/actions/"+url.PathEscape(x.ID)+suffix, nil, strconv.FormatInt(x.Version, 10))
			}
		}
		return nil, fmt.Errorf("action %s not found", a[0])
	}
}

// snoozeDate turns "3d" into the date that many days after now; other text passes
// through for the server to validate.
func snoozeDate(s string, now time.Time) (string, error) {
	days, ok := strings.CutSuffix(s, "d")
	if !ok {
		return s, nil
	}
	n, err := strconv.Atoi(days)
	if err != nil || n < 1 || n > 3650 {
		return "", fmt.Errorf("snooze %q: want 1d to 3650d or YYYY-MM-DD", s)
	}
	return now.AddDate(0, 0, n).Format(time.DateOnly), nil
}

func (cmd clientCommand) usage() string {
	s := "lokerctl " + cmd.name
	for _, a := range strings.Fields(cmd.args) {
		s += " <" + a + ">"
	}
	for _, f := range cmd.flags {
		if slices.Contains(boolFlags, f) {
			s += " [--" + f + "]"
		} else {
			s += " [--" + f + " <v>]"
		}
	}
	return s + " [--json|--human]"
}

// parseArgs allows flags before, between and after positional arguments. f holds only
// the flags that were given.
func (cmd clientCommand) parseArgs(args []string) (positional []string, f map[string]string, human bool, err error) {
	set := flag.NewFlagSet(cmd.name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	asJSON := set.Bool("json", false, "")
	asTable := set.Bool("human", false, "")
	f = map[string]string{}
	for _, name := range cmd.flags {
		if slices.Contains(boolFlags, name) {
			set.BoolFunc(name, "", func(v string) error {
				on, err := strconv.ParseBool(v)
				if on {
					f[name] = "true"
				}
				return err
			})
		} else {
			set.Func(name, "", func(v string) error { f[name] = v; return nil })
		}
	}
	for {
		if err := set.Parse(args); err != nil {
			return nil, nil, false, fmt.Errorf("%w\nusage: %s", err, cmd.usage())
		}
		rest := set.Args()
		if used := len(args) - len(rest); used > 0 && args[used-1] == "--" {
			positional = append(positional, rest...)
			break
		}
		if len(rest) == 0 {
			break
		}
		positional, args = append(positional, rest[0]), rest[1:]
	}
	if len(positional) != len(strings.Fields(cmd.args)) || slices.Contains(positional, "") || *asJSON && *asTable {
		return nil, nil, false, errors.New("usage: " + cmd.usage())
	}
	return positional, f, *asTable, nil
}

// runClient runs `lokerctl <area> ...`; args follow the area.
func runClient(ctx context.Context, area string, args []string, out io.Writer) error {
	words := append([]string{area}, args...)
	var usages []string
	for _, cmd := range clientCommands {
		name := strings.Fields(cmd.name)
		if name[0] != area {
			continue
		}
		usages = append(usages, cmd.usage())
		if len(words) < len(name) || !slices.Equal(words[:len(name)], name) {
			continue
		}
		positional, f, human, err := cmd.parseArgs(words[len(name):])
		if err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		b, err := cmd.run(ctx, c, positional, f)
		if err != nil {
			return err
		}
		if human {
			return printHuman(out, area, b)
		}
		_, err = fmt.Fprintf(out, "%s\n", strings.TrimSpace(string(b)))
		return err
	}
	return errors.New("usage:\n  " + strings.Join(usages, "\n  "))
}
