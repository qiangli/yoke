// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"encoding/json"
	"net/http"
)

// todayManifestJSON builds the installable web app manifest for Today,
// scoped to exactly the path this answer came from — never the console
// origin, so installing Today can never open Sprint, Team or the launcher.
// scope must be the Today page's own external path (prefix included, where
// one applies), trailing-slashed; iconPrefix is resolved the same way a
// browser resolves a manifest icon src: relative to the manifest's own URL.
func todayManifestJSON(scope, iconPrefix string) []byte {
	type icon struct {
		Src     string `json:"src"`
		Sizes   string `json:"sizes"`
		Type    string `json:"type"`
		Purpose string `json:"purpose"`
	}
	m := struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		ID              string `json:"id"`
		StartURL        string `json:"start_url"`
		Scope           string `json:"scope"`
		Display         string `json:"display"`
		ThemeColor      string `json:"theme_color"`
		BackgroundColor string `json:"background_color"`
		Icons           []icon `json:"icons"`
	}{
		Name: "Bashy", ShortName: "Bashy", ID: scope, StartURL: scope, Scope: scope,
		Display: "standalone", ThemeColor: "#6141e8", BackgroundColor: "#ffffff",
		Icons: []icon{
			{Src: iconPrefix + "today-house-192.png", Sizes: "192x192", Type: "image/png", Purpose: "any"},
			{Src: iconPrefix + "today-house-512.png", Sizes: "512x512", Type: "image/png", Purpose: "any"},
			{Src: iconPrefix + "today-house-512-maskable.png", Sizes: "512x512", Type: "image/png", Purpose: "maskable"},
		},
	}
	b, _ := json.Marshal(m)
	return b
}

func writeTodayManifest(w http.ResponseWriter, scope, iconPrefix string) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(todayManifestJSON(scope, iconPrefix))
}
