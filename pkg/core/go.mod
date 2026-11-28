module github.com/qiangli/yoke/pkg/core

// Nested module (Sprint 749): the bashy core. It may depend only on the
// standard library, the Bash# binary's module graph (bash, bashsharp,
// coreutils and what they pull in) and gopkg.in/yaml.v3; deps_test.go
// enforces it. A change or pin bump anywhere else then never rebuilds the
// core or invalidates its build and test cache.
go 1.26

toolchain go1.27.4
