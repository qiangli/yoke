// Copyright (c) 2026 qiangli
// See LICENSE for licensing information

package webconsole

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/hostguard"
	"github.com/qiangli/yoke/pkg/shape/appserver"
)

func (a *shapedApp) copyDataMode() (string, error) {
	if a.upstream == "" {
		return appserver.DataOwn, nil
	}
	fix := fmt.Sprintf("inspect the copy and open its owner app with `bashy app show '%s'`", strings.ReplaceAll(a.name, "'", "'\\''"))
	repo, err := a.open()
	if err != nil {
		return "", fmt.Errorf("open copy source: %w. Fix: %s", err, fix)
	}
	ref, err := repo.Reference(fleet.ShapedUpstreamBranch, true)
	if err != nil {
		return "", fmt.Errorf("read author snapshot ref: %w. Fix: %s", err, fix)
	}
	tip, err := repo.CommitObject(ref.Hash())
	if err != nil {
		return "", fmt.Errorf("read author snapshot commit: %w. Fix: %s", err, fix)
	}
	mode, err := appserver.SnapshotDataMode(tip)
	if err != nil {
		return "", fmt.Errorf("read author snapshot data mode: %w. Fix: %s", err, fix)
	}
	if mode == appserver.DataMerge {
		return "", fmt.Errorf("data mode merge is declared by the app's author and is not built yet. Fix: %s", fix)
	}
	return mode, nil
}

func ownerDataRelay(route, email, fix string) (http.Handler, error) {
	endpoint, err := fleet.ParseOwnerAppBase(route)
	if err != nil {
		return nil, fmt.Errorf("invalid owner app route: %w. Fix: %s", err, fix)
	}
	target, err := url.Parse(endpoint.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid normalized owner app route. Fix: %s", fix)
	}
	transport, err := fleet.NewOwnerAppTransport(endpoint, email)
	if err != nil {
		return nil, fmt.Errorf("configure member credential exchange: %w. Fix: %s", err, fix)
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.URL.RawQuery = r.In.URL.RawQuery
			r.Out.URL.ForceQuery = r.In.URL.ForceQuery
			stripRelayIdentity(r.Out.Header)
			stripRelayIdentity(r.Out.Trailer)
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "owner app request or member credential exchange failed. Fix: "+fix, http.StatusBadGateway)
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Keep the authenticated request under the owner app mount even if
		// the receiving router normalizes dot segments or separators.
		if strings.ContainsAny(r.URL.Path, "\\") {
			http.Error(w, "owner app path contains a backslash. Fix: "+fix, http.StatusBadRequest)
			return
		}
		for part := range strings.SplitSeq(r.URL.Path, "/") {
			if part == "." || part == ".." {
				http.Error(w, "owner app path contains a dot segment. Fix: "+fix, http.StatusBadRequest)
				return
			}
		}
		proxy.ServeHTTP(w, r)
	}), nil
}

func stripRelayIdentity(headers http.Header) {
	for key := range headers {
		switch name := strings.ToLower(key); {
		case name == "authorization", name == "proxy-authorization", name == "cookie", name == "forwarded",
			strings.HasPrefix(name, "remote-"), strings.HasPrefix(name, "x-remote-"),
			strings.HasPrefix(name, "x-forwarded-"), strings.HasPrefix(name, "x-periscope-"),
			strings.HasPrefix(name, "x-outpost-"), strings.HasPrefix(name, "x-bashy-"):
			delete(headers, key)
		}
	}
}

func (a *shapedApp) startDataRelay(ctx context.Context) (string, *http.Server, error) {
	fix := fmt.Sprintf("check the member account and owner route with `bashy app show '%s'`", strings.ReplaceAll(a.name, "'", "'\\''"))
	handler, err := ownerDataRelay(a.upstream, a.opts.Email, fix)
	if err != nil {
		return "", nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return "", nil, fmt.Errorf("bind owner data relay: %w. Fix: %s", err, fix)
	}
	// Stand hostguard in front of the owner-data relay: it injects the
	// owner's member credential downstream, so only a request made to this
	// computer's own name, from no web page, may reach it. The only caller is
	// the local shaped-app server over loopback with no Origin, which passes.
	server := &http.Server{
		Handler: hostguard.Wrap(hostguard.Options{}, handler), ReadHeaderTimeout: 10 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	go func() { _ = server.Serve(listener) }()
	return "http://" + listener.Addr().String() + "/", server, nil
}
