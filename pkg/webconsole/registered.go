// Copyright (c) 2025 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"fmt"

	"github.com/qiangli/yoke/pkg/atlas"
	"github.com/qiangli/yoke/pkg/fleet"
)

// Registered apps (`bashy app add`) are the rod beside the stock panels: a
// named loopback proxy, shaped source tree, or linked static directory at
// /<name>/. The record is persisted in the fleet ring, so discovery READS data
// and never execs — the rule --app has to spend a probe to honor.

// appMeta turns a registered record into the contract Validate checks. The
// record's auth IS operator policy (the operator wrote it), so unlike a probed
// binary's self-description it is kept, not forced to system.
func appMeta(a fleet.App) AppMeta {
	m := AppMeta{
		SchemaVersion: MetaSchema,
		Name:          a.Name,
		Label:         a.Label,
		Icon:          a.Icon,
		Tip:           a.Tip,
		Mount:         a.Name,
		Mode:          atlas.WebProxy,
		Port:          a.Port,
		Start:         a.Start,
		Auth:          a.Auth,
		LoginPath:     a.LoginPath,
	}
	if m.Label == "" {
		m.Label = m.Name
	}
	// Keep the saved registration and any custom label intact.
	if m.Name == "today" && (m.Label == "Today" || m.Label == "today") {
		m.Label = "Brief"
	}
	if m.Auth == "" {
		m.Auth = AuthSystem
	}
	if m.Auth != AuthCustom {
		m.LoginPath = ""
	}
	if a.IsShaped() {
		m.inProcess, m.shaped, m.Mode = true, true, atlas.WebInProcess
	} else if a.IsSite() {
		m.inProcess, m.Mode = true, atlas.WebInProcess
	}
	return m
}

// ValidateRegisteredApp is the check `bashy app add`/`set` wire into the
// fleet store (fleet.WithAppValidate): the same one discovery applies, against
// the mounts bashy ships.
func ValidateRegisteredApp(a fleet.App) error {
	return appMeta(a).Validate(TakenMounts(stockPanels()))
}

// discoverRegistered reads the registered-app ring into panels. A bad
// or colliding record is reported and skipped; the launcher still comes up.
func discoverRegistered(taken map[string]bool) ([]Panel, []error) {
	apps, errs := fleet.New().Apps()
	var out []Panel
	for _, a := range apps {
		if a.IsRetired() {
			continue
		}
		if err := a.Validate(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}
		m := appMeta(a)
		if err := m.Validate(taken); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name, err))
			continue
		}
		taken[m.Mount] = true
		if a.IsShaped() {
			out = append(out, Panel{
				Name: m.Mount, Label: m.Label, Path: "/" + m.Mount + "/",
				LaunchPath: "/shape/" + m.Mount + "/",
				Mode:       atlas.WebInProcess, Icon: m.Icon, Tip: m.Tip, Auth: m.Auth,
				ReleaseRevision: a.ReleaseRevision, ShapedSource: a.Source, ShapedUpstream: a.Upstream, Shaping: a.Shaping, Source: "registered", Available: true,
			})
			continue
		}
		if a.IsSite() {
			out = append(out, Panel{
				Name: m.Mount, Label: m.Label, Path: "/" + m.Mount + "/",
				Mode: atlas.WebInProcess, Icon: m.Icon, Tip: m.Tip, Auth: m.Auth,
				LoginPath: m.LoginPath, SiteSource: a.Source, Source: "registered", Available: true,
			})
			continue
		}
		out = append(out, Panel{
			Name:        m.Mount,
			Label:       m.Label,
			Path:        "/" + m.Mount + "/",
			Mode:        atlas.WebProxy,
			Port:        m.Port,
			Start:       m.Start,
			StartIsFull: true,
			Icon:        m.Icon,
			Tip:         m.Tip,
			Auth:        m.Auth,
			LoginPath:   m.LoginPath,
			Source:      "registered",
			Available:   true,
		})
	}
	return out, errs
}
