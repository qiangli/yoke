package watch

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/qiangli/yoke/internal/textfence"
	"github.com/qiangli/yoke/pkg/issue"
)

type intakeSink struct {
	opts            BuildOptions
	spec            SinkSpec
	signature, text *template.Template
	store           *issue.Store
	previewed       map[string]string
}

func newIntakeSink(opts BuildOptions, spec SinkSpec) (*intakeSink, error) {
	if strings.TrimSpace(spec.Source) == "" || strings.ContainsRune(spec.Source, 0) {
		return nil, fmt.Errorf("intake requires a nonempty source without NUL")
	}
	if !issue.ValidWord(spec.Kind) {
		return nil, fmt.Errorf("invalid intake kind %q; set kind to a lowercase word such as idea and retry bashy watch --rules FILE", spec.Kind)
	}
	if strings.ContainsAny(spec.App, `/\`) || spec.App == "." || spec.App == ".." {
		return nil, fmt.Errorf("intake app %q: use a single app name", spec.App)
	}
	parse := func(name, src string) (*template.Template, error) {
		if strings.TrimSpace(src) == "" {
			return nil, fmt.Errorf("intake requires a %s template", name)
		}
		return template.New(name).Option("missingkey=error").Parse(src)
	}
	sig, err := parse("signature", spec.Signature)
	if err != nil {
		return nil, err
	}
	body, err := parse("text", spec.Text)
	if err != nil {
		return nil, err
	}
	if opts.IntakeStore == nil || (!opts.Apply && opts.Preview == nil) {
		return nil, fmt.Errorf("intake requires a store and a preview writer; run bashy watch --rules FILE")
	}
	store, err := opts.IntakeStore(spec.App)
	if err != nil {
		return nil, err
	}
	if opts.Context == nil {
		opts.Context = context.Background()
	}
	return &intakeSink{
		opts: opts, spec: spec, store: store,
		signature: sig, text: body, previewed: map[string]string{},
	}, nil
}

func (s *intakeSink) Deliver(a Alert) error {
	record := a.Fields
	if ev := a.Event; ev != nil {
		if len(ev.Raw) > 0 {
			record = recordFrom(ev.Raw, nil, false).Fields
		} else {
			record = map[string]any{"key": ev.Key, "text": ev.Text, "attrs": ev.Attrs, "after": ev.After, "before": ev.Before}
		}
	}
	render := func(t *template.Template) (string, error) {
		var b strings.Builder
		if err := t.Execute(&b, record); err != nil {
			return "", err
		}
		if strings.TrimSpace(b.String()) == "" {
			return "", fmt.Errorf("intake %s rendered empty; select a nonempty record field", t.Name())
		}
		return b.String(), nil
	}
	sig, err := render(s.signature)
	if err != nil {
		return err
	}
	body, err := render(s.text)
	if err != nil {
		return err
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	report := issue.Issue{
		Source: s.spec.Source, Kind: s.spec.Kind, App: s.spec.App,
		Signature: s.spec.Source + "\x00" + sig, Text: body,
		Snapshot: fmt.Sprintf("%x", sha256.Sum256(data)),
	}
	if s.opts.Apply {
		// File fences the request text and compares snapshots under the store lock.
		_, err := issue.File(s.opts.Context, s.store, report)
		return err
	}
	if s.previewed[sig] == report.Snapshot {
		return nil
	}
	current, err := issue.SnapshotCurrent(s.store, report)
	if err != nil || current {
		return err
	}
	_, err = fmt.Fprintf(s.opts.Preview, "watch: would file %s source=%q signature=%q app=%q (use --apply)\n%s", report.Kind, report.Source, sig, report.App, textfence.FenceUntrusted("REQUEST", body))
	if err == nil {
		s.previewed[sig] = report.Snapshot
	}
	return err
}

// intakeBaseline offers existing poll records to match and change rules without
// arming stateful rules or notifying the invocation's transition sinks.
func (e *Engine) intakeBaseline(p *PollSource, now time.Time) {
	events := DiffRecords(nil, p.prevRecs, Meta{Source: p.Name(), Locator: p.Locator, At: now})
	for _, rule := range e.cfg.Rules {
		match, ok := rule.(*predRule)
		if !ok {
			continue
		}
		for _, ev := range events {
			for _, a := range match.On(ev, now) {
				e.fileRecord(a)
				e.count++
			}
		}
	}
}
