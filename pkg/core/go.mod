module github.com/qiangli/yoke/pkg/core

// Nested module (Sprint 749): the bashy core. It may depend only on the
// standard library, the Bash# binary's module graph (bash, bashsharp,
// coreutils and what they pull in) and gopkg.in/yaml.v3. The bashy
// core module boundary test enforces it. A change or pin bump anywhere else then never rebuilds the
// core or invalidates its build and test cache.
go 1.27

toolchain go1.27.5

require (
	github.com/qiangli/bash v0.0.0-20261212090226-c5a33980dc88
	github.com/spf13/cobra v1.10.2
	github.com/spf13/pflag v1.0.10
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	golang.org/x/mod v0.29.0 // indirect
	golang.org/x/sys v0.42.0 // indirect
	golang.org/x/term v0.41.0 // indirect
	golang.org/x/text v0.9.0 // indirect
)
