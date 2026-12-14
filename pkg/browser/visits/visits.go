// Package visits keeps browser observations in the owner's private shaping
// directory. It owns no transport, publication hook or command-log writer.
package visits

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/shape/state"
)

type visit struct {
	Address string    `json:"address"`
	Title   string    `json:"title"`
	Time    time.Time `json:"time"`
}

const name = "visits.jsonl"

// Record writes one local observation. Browser tools and the extension hub
// pass an empty home for the current host. A tab is never a URL to fetch.
func Record(home, address, title string) error {
	if home == "" {
		var err error
		home, err = state.Home()
		if err != nil {
			return err
		}
	}
	if !state.AutoEnabled(home) {
		return nil
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	u.User = nil
	u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = "", "", "", false
	address = u.String()
	if len(address) > 4096 {
		return nil
	}
	title = strings.Join(strings.Fields(title), " ")
	if len(title) > 1024 {
		title = title[:1024]
	}
	b, err := json.Marshal(visit{address, title, time.Now().UTC()})
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "shape")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// URLs is the duty's narrow input. Titles never enter a wish or a worker brief.
func URLs(home string) ([]string, error) {
	root, err := os.OpenRoot(filepath.Join(home, "shape"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var urls []string
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var v visit
		if json.Unmarshal(lines.Bytes(), &v) == nil && !v.Time.IsZero() && v.Address != "" {
			urls = append(urls, v.Address)
		}
	}
	return urls, lines.Err()
}
