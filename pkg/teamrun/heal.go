package teamrun

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/coreutils/pkg/lockfile"
)

// HealStep records one action or observation of the background session heal pass.
type HealStep struct {
	At         time.Time `json:"at"`
	Session    string    `json:"session"`
	Member     string    `json:"member,omitempty"`
	Action     string    `json:"action"` // enter | escalate | free | unknown
	Reason     string    `json:"reason"`
	MsgID      string    `json:"msg_id,omitempty"`
	ScreenHash string    `json:"screen_hash,omitempty"`
}

// HealEscalationHop records one notified link in the chain of command for a silent session.
type HealEscalationHop struct {
	Role    string    `json:"role,omitempty"`
	Member  string    `json:"member,omitempty"`
	Session string    `json:"session,omitempty"`
	At      time.Time `json:"at"`
}

// HealSessionState persists per-launch stall and free tracking across sweeps.
type HealSessionState struct {
	Session          string              `json:"session"`
	Member           string              `json:"member,omitempty"`
	PID              int                 `json:"pid,omitempty"`
	HolderStart      string              `json:"holder_start,omitempty"`
	StallMsgID       string              `json:"stall_msg_id,omitempty"`
	StallMsgAt       time.Time           `json:"stall_msg_at,omitzero"`
	Sender           string              `json:"sender,omitempty"`
	EnterAt          time.Time           `json:"enter_at,omitzero"`
	EscalatedAt      time.Time           `json:"escalated_at,omitzero"`
	EscalatedTo      string              `json:"escalated_to,omitempty"`
	EscalatedRole    string              `json:"escalated_role,omitempty"`
	EscalatedSession string              `json:"escalated_session,omitempty"`
	BossAnswered     bool                `json:"boss_answered,omitempty"`
	Notified         []HealEscalationHop `json:"notified,omitempty"`
	OwnerEscalatedAt time.Time           `json:"owner_escalated_at,omitzero"`
	FreeSince        time.Time           `json:"free_since,omitzero"`
	FreeToldAt       time.Time           `json:"free_told_at,omitzero"`
	LastTurnEnded    time.Time           `json:"last_turn_ended,omitzero"`
	Unknown          bool                `json:"unknown,omitempty"`
	LastStep         *HealStep           `json:"last_step,omitempty"`
}

// HealSettings describes the host and per-session auto-heal switches.
type HealSettings struct {
	On       bool            `json:"on"`
	Sessions map[string]bool `json:"sessions,omitempty"`
}

func teamDir() (string, error) {
	p, err := Path()
	if err != nil {
		return "", err
	}
	return filepath.Dir(p), nil
}

func healStatePath() (string, error) {
	dir, err := teamDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "heal-state.json"), nil
}

func healLogPath() (string, error) {
	dir, err := teamDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "heal.jsonl"), nil
}

func settingsPath() (string, error) {
	dir, err := teamDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "settings.json"), nil
}

// HealSessionKey uniquely identifies one live launch of a session.
func HealSessionKey(session string, pid int, holderStart string) string {
	return fmt.Sprintf("%s:%d:%s", strings.TrimSpace(session), pid, strings.TrimSpace(holderStart))
}

func envHealOff() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("BASHY_HEAL"))) {
	case "0", "off", "false", "no":
		return true
	}
	return false
}

// ReadHealSettings loads the general and per-session heal switches.
func ReadHealSettings() (HealSettings, error) {
	out := HealSettings{On: !envHealOff()}
	path, err := settingsPath()
	if err != nil {
		return out, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return HealSettings{On: false}, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg struct {
		Heal     *bool           `json:"heal"`
		Sessions map[string]bool `json:"heal_sessions"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return HealSettings{On: false}, fmt.Errorf("read %s: %w", path, err)
	}
	if cfg.Heal != nil && !*cfg.Heal {
		out.On = false
	}
	if envHealOff() {
		out.On = false
	}
	if len(cfg.Sessions) > 0 {
		out.Sessions = make(map[string]bool, len(cfg.Sessions))
		for k, v := range cfg.Sessions {
			if nk := strings.TrimSpace(k); nk != "" {
				out.Sessions[nk] = v
			}
		}
	}
	return out, nil
}

// HealEnabled reports whether background session auto-heal is turned on.
func HealEnabled() (bool, error) {
	cfg, err := ReadHealSettings()
	return cfg.On, err
}

// HealSessionEnabled resolves the switch for one session/member, falling back to defaultOn.
func HealSessionEnabled(session, member string, defaultOn bool) (on bool, explicit bool, err error) {
	cfg, err := ReadHealSettings()
	if err != nil || !cfg.On {
		return false, false, err
	}
	for _, key := range []string{session, member} {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		for k, v := range cfg.Sessions {
			if strings.EqualFold(k, key) {
				return v, true, nil
			}
		}
	}
	return defaultOn, false, nil
}

// SetHealSetting updates general or per-session heal settings while preserving other team settings.
func SetHealSetting(general *bool, session string, sessionOn *bool) (HealSettings, error) {
	path, err := settingsPath()
	if err != nil {
		return HealSettings{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return HealSettings{}, err
	}
	l, err := lockfile.AcquireWithin(path+".lock", 5*time.Second, lockfile.Holder{Intent: "team settings"})
	if err != nil {
		return HealSettings{}, err
	}
	defer func() { _ = l.Release() }()

	raw := map[string]any{}
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return HealSettings{}, err
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &raw); err != nil {
			return HealSettings{}, fmt.Errorf("read %s: %w", path, err)
		}
	}
	if general != nil {
		raw["heal"] = *general
	}
	session = strings.TrimSpace(session)
	if session != "" && sessionOn != nil {
		sessions := map[string]bool{}
		if existing, ok := raw["heal_sessions"]; ok {
			if buf, e := json.Marshal(existing); e == nil {
				_ = json.Unmarshal(buf, &sessions)
			}
		}
		for k := range sessions {
			if strings.EqualFold(k, session) && k != session {
				delete(sessions, k)
			}
		}
		sessions[session] = *sessionOn
		raw["heal_sessions"] = sessions
	}
	encoded, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return HealSettings{}, err
	}
	if err := writeWhole(path, encoded); err != nil {
		return HealSettings{}, err
	}
	return ReadHealSettings()
}

// LoadHealSessions returns the persisted per-session heal state map.
func LoadHealSessions() (map[string]HealSessionState, error) {
	path, err := healStatePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]HealSessionState{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string]HealSessionState{}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]HealSessionState{}
	}
	return out, nil
}

// LookupHealSession finds the recorded heal state for one live launch.
func LookupHealSession(session string, pid int, holderStart string) (HealSessionState, bool) {
	if strings.TrimSpace(session) == "" {
		return HealSessionState{}, false
	}
	all, err := LoadHealSessions()
	if err != nil {
		return HealSessionState{}, false
	}
	if st, ok := all[HealSessionKey(session, pid, holderStart)]; ok {
		return st, true
	}
	for _, st := range all {
		if st.Session == session && (pid == 0 || st.PID == 0 || st.PID == pid) && (holderStart == "" || st.HolderStart == "" || st.HolderStart == holderStart) {
			return st, true
		}
	}
	return HealSessionState{}, false
}

// UpdateHealSessions atomically updates per-session heal state and records any new steps.
func UpdateHealSessions(change func(map[string]HealSessionState) ([]HealStep, error)) error {
	path, err := healStatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	l, err := lockfile.AcquireWithin(path+".lock", 5*time.Second, lockfile.Holder{Intent: "team heal state"})
	if err != nil {
		return err
	}
	stateMap, err := LoadHealSessions()
	if err != nil {
		_ = l.Release()
		return err
	}
	steps, err := change(stateMap)
	if err != nil {
		_ = l.Release()
		return err
	}
	b, err := json.MarshalIndent(stateMap, "", "  ")
	if err != nil {
		_ = l.Release()
		return err
	}
	if err := writeWhole(path, b); err != nil {
		_ = l.Release()
		return err
	}
	_ = l.Release()

	for _, step := range steps {
		if err := appendHealLog(step); err != nil {
			return err
		}
	}
	if len(steps) > 0 {
		last := steps[len(steps)-1]
		_, err = Update(func(s *State) error {
			cp := last
			s.LastHeal = &cp
			return nil
		})
		return err
	}
	return nil
}

// RecordHealStep appends one step to heal.jsonl and updates State.LastHeal.
func RecordHealStep(step HealStep) error {
	if step.At.IsZero() {
		step.At = time.Now().UTC()
	}
	if err := appendHealLog(step); err != nil {
		return err
	}
	_, err := Update(func(s *State) error {
		cp := step
		s.LastHeal = &cp
		return nil
	})
	return err
}

func appendHealLog(step HealStep) error {
	path, err := healLogPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	line, err := json.Marshal(step)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ReadHealSteps returns all logged heal steps, oldest first.
func ReadHealSteps() ([]HealStep, error) {
	path, err := healLogPath()
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []HealStep
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var step HealStep
		if json.Unmarshal([]byte(line), &step) == nil {
			out = append(out, step)
		}
	}
	return out, sc.Err()
}
