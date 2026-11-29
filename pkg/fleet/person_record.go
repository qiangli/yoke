package fleet

import "github.com/qiangli/yoke/pkg/assetring"

// Person is a human principal. Standalone-first: a local entry needs no
// account. When the host is paired, Email is the authoritative identity.
type Person struct {
	RecordLifecycle `yaml:",inline" schema:"-"`
	Handle          string   `yaml:"handle" json:"handle"`
	Aliases         []string `yaml:"aliases,omitempty" json:"aliases,omitempty"`
	Display         string   `yaml:"display,omitempty" json:"display,omitempty"`
	Email           string   `yaml:"email,omitempty" json:"email,omitempty"`

	// OSUsers maps a host name to this person's account name there. It is
	// deliberately per-host: assuming the local $USER exists on a remote
	// box is the single most common way a cross-host reach fails.
	OSUsers map[string]string `yaml:"os_users,omitempty" json:"os_users,omitempty"`
	// DefaultOSUser is used for hosts absent from OSUsers.
	DefaultOSUser string `yaml:"default_os_user,omitempty" json:"default_os_user,omitempty"`

	Hosts  []string `yaml:"hosts,omitempty" json:"hosts,omitempty"`
	Source string   `yaml:"source,omitempty" json:"source,omitempty"` // local | cloud

	Ring assetring.Ring `yaml:"-" json:"ring"`
}

// OSUserFor returns this person's account name on host, and whether the
// binding was explicit. A false second result means the caller is about
// to guess — say so rather than silently assuming.
func (p Person) OSUserFor(host string) (string, bool) {
	if u, ok := p.OSUsers[host]; ok && u != "" {
		return u, true
	}
	if p.DefaultOSUser != "" {
		return p.DefaultOSUser, true
	}
	return "", false
}

// Names returns the person's handle and every alias.
func (p Person) Names() []string { return names(p.Handle, p.Aliases) }
