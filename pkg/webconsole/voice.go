package webconsole

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/coopauth"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/providerselector"
)

const voiceLimit = 8 << 20
const voiceFix = `Install uv and ffmpeg, then run bashy src fetch bashy && bashy --bashsharp "$(bashy src path bashy)/bundled/defaults/bashy-defaults.bsh" apply --only transcribe-whisperx`

// Only local command records participate. Never fall through to vendor tools,
// API providers, downloads or the cloud overlay.
func localTranscriber(ctx context.Context, file string) *exec.Cmd {
	records, _ := fleet.New(fleet.WithoutCloudOverlay()).Commands()
	opt := providerselector.Options{Role: "transcribe", Route: "oss", Request: map[string]any{"audio": file, "format": "txt"}}
	choice, err := providerselector.Select(providerselector.Project(records, nil, opt), opt)
	if err != nil {
		return nil
	}
	for _, rec := range records {
		if rec.Name != choice.Name || rec.Download != nil {
			continue
		}
		self := "bashy"
		if bin, err := os.Executable(); err == nil && strings.EqualFold(strings.TrimSuffix(filepath.Base(bin), ".exe"), "bashy") {
			self = bin
		}
		args := rec.Argv(self, "", nil)
		if len(args) == 0 {
			return nil
		}
		if len(args) >= 3 && args[1] == "--bashsharp" {
			if info, err := os.Stat(args[2]); err != nil || !info.Mode().IsRegular() {
				return nil
			}
		}
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		if _, err := exec.LookPath(args[0]); err != nil {
			return nil
		}
		cmd.Dir = rec.Cwd
		cmd.Env = append(cmd.Environ(), rec.Env...)
		return cmd
	}
	return nil
}

// LocalTranscribeAvailable reports whether this host has a runnable provider.
func LocalTranscribeAvailable() bool {
	return localTranscriber(context.Background(), "clip.webm") != nil
}

// LocalTranscribe uses the same offline service request for the CLI and Steward.
func LocalTranscribe(ctx context.Context, file string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	cmd := localTranscriber(ctx, file)
	if cmd == nil {
		return "", errors.New(voiceFix)
	}
	path, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected an audio file")
	}
	dir, err := os.MkdirTemp("", "voice-result-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	req := filepath.Join(dir, "request.json")
	body, _ := json.Marshal(map[string]string{"schema_version": "bashy-svc-request-v1", "audio": path, "format": "txt"})
	if err := os.WriteFile(req, body, 0600); err != nil {
		return "", err
	}
	cmd.Env = append(cmd.Env, "BASHY_SVC_REQUEST="+req, "BASHY_SVC_OUT="+dir)
	data, err := cmd.Output()
	if err != nil {
		return "", errors.New("Local transcription failed. Check the provider with bashy transcribe-whisperx --doctor --json")
	}
	// The rod's top-level text is its title. Read only its plain-text artifact.
	var result struct {
		Outputs []struct {
			Path      string
			MediaType string `json:"media_type"`
		}
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", errors.New("invalid local transcription result")
	}
	for _, out := range result.Outputs {
		if out.MediaType != "text/plain" {
			continue
		}
		f, err := os.OpenInRoot(dir, out.Path)
		if err != nil {
			break
		}
		text, err := io.ReadAll(io.LimitReader(f, voiceLimit+1))
		f.Close()
		if transcript := strings.TrimSpace(string(text)); err == nil && len(text) <= voiceLimit && transcript != "" {
			return transcript, nil
		}
	}
	return "", errors.New("no transcript returned by local provider")
}

func (s *server) handleVoiceTranscribe(w http.ResponseWriter, r *http.Request) {
	if !s.dashboardOwner(w, r) {
		return
	}
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	if !coopauth.IsLoopbackAddr(r.RemoteAddr) || coopauth.ArrivedViaCloud(r) {
		fail(403, "Use the Steward window on this machine.")
		return
	}
	available := LocalTranscribeAvailable()
	if r.Method == http.MethodGet {
		fix := ""
		if !available {
			fix = voiceFix
		}
		writeJSON(w, 200, map[string]any{"available": available, "fix": fix})
		return
	}
	if !available {
		fail(503, voiceFix)
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	ext := map[string]string{"audio/webm": ".webm", "audio/mp4": ".m4a", "audio/ogg": ".ogg", "audio/wav": ".wav"}[media]
	if ext == "" {
		fail(415, "Expected WebM, MP4, Ogg or WAV audio.")
		return
	}
	f, err := os.CreateTemp("", "voice-*"+ext)
	if err != nil {
		fail(500, "Cannot create local recording.")
		return
	}
	defer os.Remove(f.Name())
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, voiceLimit))
	closeErr := f.Close()
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		fail(413, "Recording exceeds 8 MiB.")
		return
	}
	if err != nil || closeErr != nil || n == 0 {
		fail(400, "Cannot read recording.")
		return
	}
	text, err := LocalTranscribe(r.Context(), f.Name())
	if err != nil {
		fail(502, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"text": text})
}
