package feed

import (
	"context"
	"fmt"
	"strings"

	"github.com/qiangli/yoke/pkg/feed/rclonestore"
)

type rcloneSink struct {
	name   string
	target string
	public string
	run    func(context.Context, ...string) ([]byte, error)
}

func openRcloneSink(cfg SinkConfig) (Sink, error) {
	return openRcloneSinkWithRunner(cfg, runRclone)
}

func openRcloneSinkWithRunner(cfg SinkConfig, run func(context.Context, ...string) ([]byte, error)) (Sink, error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("feed: rclone sink name is required")
	}
	if strings.ContainsAny(cfg.Name, `/\`) || cfg.Name == "." || cfg.Name == ".." {
		return nil, fmt.Errorf("feed: rclone sink: invalid name %q", cfg.Name)
	}
	if cfg.Target == "" {
		return nil, fmt.Errorf("feed: rclone sink %q: target (remote:path) is required", cfg.Name)
	}
	public, err := normalizePublicURL(cfg.PublicURL)
	if err != nil {
		return nil, fmt.Errorf("feed: rclone sink %q: %w", cfg.Name, err)
	}
	return &rcloneSink{name: cfg.Name, target: cfg.Target, public: public, run: run}, nil
}

func (s *rcloneSink) Name() string { return s.name }
func (s *rcloneSink) Kind() string { return "rclone" }

func (s *rcloneSink) dest(relPath string) string {
	return strings.TrimSuffix(s.target, "/") + "/" + relPath
}

var runRclone = rclonestore.Run

// Put uploads data to <target>/<relPath> via `rclone copyto`. A configured
// public URL takes precedence; otherwise it tries `rclone link`. Remotes
// without link support (e.g. local paths) return the destination path as a
// Get reference. That path is not a public URL and cannot enter the registry.
func (s *rcloneSink) Put(ctx context.Context, relPath string, data []byte) (string, error) {
	rp, err := validateRelPath(relPath)
	if err != nil {
		return "", err
	}
	dest := s.dest(rp)
	if err := rclonestore.Upload(ctx, s.run, s.name, dest, data); err != nil {
		return "", err
	}
	if u := rclonePublicURL(ctx, s.run, dest, s.public, rp); u != "" {
		return u, nil
	}
	return dest, nil
}

// Get downloads ref via `rclone cat`. ref is a relPath or the
// "<target>/<relPath>" URL Put returned; a public `rclone link` URL cannot
// be mapped back to an rclone path, so use the relPath for those.
func (s *rcloneSink) Get(ctx context.Context, ref string) ([]byte, error) {
	base := strings.TrimSuffix(s.target, "/")
	dest := ref
	switch {
	case strings.HasPrefix(ref, s.public+"/") && s.public != "":
		rp, err := validateRelPath(strings.TrimPrefix(ref, s.public+"/"))
		if err != nil {
			return nil, err
		}
		dest = base + "/" + rp
	case strings.HasPrefix(ref, base+"/") || ref == s.target:
		dest = ref
	case strings.Contains(ref, "://"):
		return nil, fmt.Errorf("feed: rclone sink %q: cannot fetch public link %q; use the relPath", s.name, ref)
	default:
		rp, err := validateRelPath(ref)
		if err != nil {
			return nil, err
		}
		dest = base + "/" + rp
	}
	out, err := s.run(ctx, "cat", dest)
	if err != nil {
		return nil, err
	}
	return out, nil
}
