package board

import (
	"fmt"
	"strconv"
	"strings"
)

func readyPanel() Panel {
	return panel{id: "ready", build: func(b *Board) PanelView {
		v := PanelView{ID: "ready", Title: "Sprints awaiting your test", Columns: []string{"sprint", "title", "acceptance", "contained", "missing", "command"}}
		for _, s := range b.ready {
			v.Rows = append(v.Rows, []string{itoa(s.ID), s.Title, s.Acceptance, strconv.FormatBool(s.Contained), strings.Join(s.Missing, ", "), s.Command})
		}
		v.Collapsed = fmt.Sprintf("%d untested", len(v.Rows))
		return v
	}}
}
