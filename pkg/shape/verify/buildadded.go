package verify

// An app may gain its first build script (appbuild.go). Nothing of the base
// says what that command should be, so a person reads it before approving: the
// evidence record carries the exact command, and every surface that offers
// Approve shows it.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	gogit "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	buildLinePrefix = "This change adds a build command: "
	buildLineLimit  = 200
	buildLineCut    = " … (cut)"
)

// AddedBuild returns the build command the candidate commit adds to a base
// without one, or "". With a pre or post hook every script is named, in the
// order npm runs them; a changed .npmrc, which can replace the shell, is said
// first. It only reads the two commits; nothing runs.
func AddedBuild(repoDir, baseSHA, candidateSHA string) (string, error) {
	repo, err := gogit.PlainOpen(repoDir)
	if err != nil {
		return "", err
	}
	base, err := repo.CommitObject(plumbing.NewHash(baseSHA))
	if err != nil {
		return "", err
	}
	cand, err := repo.CommitObject(plumbing.NewHash(candidateSHA))
	if err != nil {
		return "", err
	}
	// A base whose package.json cannot be read states no build, as in appBuild.
	was, err := commitPackage(base)
	if err == nil && was.Scripts["build"] != "" {
		return "", nil
	}
	is, err := commitPackage(cand)
	if err != nil || is.Scripts["build"] == "" {
		return "", err
	}
	command := is.Scripts["build"]
	if is.Scripts["prebuild"] != "" || is.Scripts["postbuild"] != "" {
		var parts []string
		for _, name := range buildScripts {
			if script := is.Scripts[name]; script != "" {
				parts = append(parts, name+": "+script)
			}
		}
		command = strings.Join(parts, "; ")
	}
	if blobHash(base, ".npmrc") != blobHash(cand, ".npmrc") {
		command = "(.npmrc changes too) " + command
	}
	return command, nil
}

func blobHash(c *object.Commit, name string) plumbing.Hash {
	f, err := c.File(name)
	if err != nil {
		return plumbing.ZeroHash
	}
	return f.Hash
}

func commitPackage(c *object.Commit) (nodePackage, error) {
	f, err := c.File("package.json")
	if errors.Is(err, object.ErrFileNotFound) {
		return nodePackage{}, nil
	}
	if err != nil {
		return nodePackage{}, err
	}
	if f.Mode != filemode.Regular && f.Mode != filemode.Executable && f.Mode != filemode.Deprecated {
		return nodePackage{}, fmt.Errorf("package.json is not a regular file")
	}
	content, err := f.Contents()
	if err != nil {
		return nodePackage{}, err
	}
	return parsePackage([]byte(content))
}

// BuildLine is the line a person reads for an added build command, "" for
// none: plain text on one line, with everything unprintable escaped, and at
// most 200 characters, ending in a sign when it was cut. The command is the
// candidate's text, so a page still sets it as text, never as markup.
func BuildLine(command string) string {
	if command == "" {
		return ""
	}
	pieces := make([]string, 0, len(command))
	length := utf8.RuneCountInString(buildLinePrefix)
	for _, r := range command {
		piece := string(r)
		if r == '\\' || !unicode.IsPrint(r) {
			quoted := strconv.QuoteRune(r)
			piece = quoted[1 : len(quoted)-1]
		}
		pieces = append(pieces, piece)
		length += utf8.RuneCountInString(piece)
	}
	// Cut between pieces, never inside an escape.
	if length > buildLineLimit {
		for length > buildLineLimit-utf8.RuneCountInString(buildLineCut) {
			length -= utf8.RuneCountInString(pieces[len(pieces)-1])
			pieces = pieces[:len(pieces)-1]
		}
		pieces = append(pieces, buildLineCut)
	}
	return buildLinePrefix + strings.Join(pieces, "")
}
