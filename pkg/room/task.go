package room

import (
	"regexp"
	"strconv"
)

var sprintLabel = regexp.MustCompile(`(?i)\bsprint[[:space:]]*#?([1-9][0-9]*)\b`)

// TaskSprint accepts one explicit sprint reference in a launch label.
func TaskSprint(label string) int64 {
	matches := sprintLabel.FindAllStringSubmatch(label, 2)
	if len(matches) != 1 {
		return 0
	}
	n, err := strconv.ParseInt(matches[0][1], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

var todoLabel = regexp.MustCompile(`(?i)\btodo[[:space:]]*#?([1-9][0-9]*|[a-f0-9]{12})\b`)

func TaskTodo(label string) string {
	matches := todoLabel.FindAllStringSubmatch(label, 2)
	if len(matches) == 1 {
		return matches[0][1]
	}
	return ""
}
