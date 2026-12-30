package board

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/resources"
	"github.com/qiangli/yoke/pkg/steward"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

//go:embed gauges.yaml
var gaugeTable []byte

type Gauge struct {
	ID      string   `json:"id"`
	Cue     string   `json:"cue"`
	Label   string   `json:"label"`
	Value   *float64 `json:"value"`
	Unit    string   `json:"unit"`
	Level   string   `json:"level"`
	Text    string   `json:"text"`
	Detail  string   `json:"detail"`
	Command string   `json:"command"`
}
type GaugeFile struct {
	SchemaVersion string     `json:"schema"`
	GeneratedAt   time.Time  `json:"generated_at"`
	Gauges        []Gauge    `json:"gauges"`
	PageAt        *time.Time `json:"page_at,omitempty"`
}
type gaugeSpec struct {
	ID, Cue, Label, Detail, Command string
	Panel, Field, Form              string
	Select, Oldest, Cost, Distinct  string
	Match, Warning                  []string
	Level                           string
	Above                           float64
	// Fix names, per cause of a missing reading (the keys of whyWords), the
	// command that brings it back.
	Fix map[string]string `yaml:"fix"`
	// WarningText says what the rows that carry a warning value are; %d is their count.
	WarningText string `yaml:"warning_text"`
}

// Why a gauge has no reading: the first cause that accounts for its rows.
// The table names, per cause, the command that brings the reading back.
const (
	noRows       = "none"         // the panel had no row for it
	unconfigured = "unconfigured" // every row is an account that is not configured
	staleRows    = "stale"        // a row was dropped as stale
	noReadingYet = "unreadable"   // the rows carry no number yet
	telemetryOff = "telemetry"    // the stack was asked and did not answer
)

var whyWords = map[string]string{
	noRows:       "No readings",
	unconfigured: "No account is configured",
	staleRows:    "Readings are stale",
	noReadingYet: "No reading yet",
	telemetryOff: "the telemetry stack is not answering",
}

func whyNoReading(rows, off, expired int) string {
	switch {
	case rows == 0:
		return noRows
	case off == rows:
		return unconfigured
	case expired > 0:
		return staleRows
	}
	return noReadingYet
}

type reading map[string]string

// Use the uncapped panel rows, plus the typed fields which aren't table cells.
// Never interpolate arbitrary cell text into the file.
func gaugeInputs(b *Board, specs []gaugeSpec) map[string][]reading {
	inputs := map[string][]reading{}
	for _, p := range b.Panels {
		if !slices.ContainsFunc(specs, func(s gaugeSpec) bool { return s.Panel == p.ID }) {
			continue
		}
		for _, row := range p.Rows {
			r := reading{}
			for i, col := range p.Columns {
				if i < len(row) {
					r[strings.ToLower(col)] = row[i]
				}
			}
			inputs[p.ID] = append(inputs[p.ID], r)
		}
	}
	if u := b.Utilization; u != nil {
		c := u.Capacity
		inputs["utilization"] = []reading{{"busy": strconv.Itoa(c.Busy), "total": strconv.Itoa(c.Busy + c.Idle)}}
	}
	for _, r := range b.Runs {
		inputs["runs"] = append(inputs["runs"], reading{"attention": strconv.FormatBool(r.Blocked || r.Stale || r.State == "blocked")})
	}
	for _, d := range b.dashboard.duties {
		inputs["steward"] = append(inputs["steward"], reading{"failed": strconv.FormatBool(d.ExitStatus != 0 || d.TimedOut)})
	}
	for _, age := range b.dashboard.ages {
		inputs["needs"] = append(inputs["needs"], reading{"age_seconds": itoa(age)})
	}
	trip := reading{}
	if b.Trip.ClosedToday != nil {
		trip["closed_today"] = strconv.Itoa(*b.Trip.ClosedToday)
	}
	if b.Trip.CostUSD != nil {
		trip["cost_usd"] = strconv.FormatFloat(*b.Trip.CostUSD, 'f', 2, 64)
		trip["estimated"] = strconv.FormatBool(b.Trip.Estimated)
	}
	trip["cost_missing"] = b.Trip.CostMissing
	if b.Trip.Failed != nil {
		trip["failures"] = strconv.Itoa(len(b.Trip.Failed))
	}
	inputs["trip"] = []reading{trip}
	return inputs
}

func evaluateGauges(b *Board, table []byte) ([]Gauge, error) {
	var specs []gaugeSpec
	dec := yaml.NewDecoder(strings.NewReader(string(table)))
	dec.KnownFields(true)
	if err := dec.Decode(&specs); err != nil {
		return nil, err
	}
	inputs := gaugeInputs(b, specs)
	var out []Gauge
	for _, s := range specs {
		switch s.Cue {
		case "fuel", "speed", "revs", "temperature", "disk", "odometer", "flat-tire", "decisions", "ready", "review", "alarm":
		default:
			return nil, fmt.Errorf("unknown gauge cue %q: check gauges.yaml", s.Cue)
		}
		g := Gauge{ID: s.ID, Cue: s.Cue, Label: s.Label, Detail: s.Detail, Command: s.Command, Level: "ok"}
		seen := map[string]bool{}
		var count, flagged float64
		var oldest int64
		var off, expired int
		if s.Form == "count" {
			g.Value = &count
		}
		if s.Form != "count" && s.Form != "number" {
			g.Unit = "%"
		}
		for _, r := range inputs[s.Panel] {
			if r["configured"] == "false" {
				off++
				continue
			}
			if s.Select == "stories" {
				if strings.HasPrefix(r["id"], "#") {
					continue
				}
			} else if s.Select != "" && strings.SplitN(r["subsystem"], " ", 2)[0] != s.Select {
				continue
			}
			raw := r[s.Field]
			if s.Form == "count" && slices.Contains(s.Warning, raw) {
				g.Level = "warning"
				flagged++
			}
			if len(s.Match) > 0 && !slices.Contains(s.Match, raw) {
				continue
			}
			if s.Distinct != "" {
				key := r[s.Distinct]
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			if s.Form == "count" {
				count++
				if s.Oldest != "" {
					age, _ := strconv.ParseInt(r[s.Oldest], 10, 64)
					oldest = max(oldest, age)
					g.Text = fmt.Sprintf("oldest %dm", oldest/60)
				}
				continue
			}
			v, err := strconv.ParseFloat(strings.TrimSuffix(raw, "%"), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			note := ""
			switch s.Form {
			case "number":
				if s.Cost != "" {
					// A day with no cost recorded has nothing to say about cost.
					switch {
					case r[s.Cost] != "":
						if dollars, err := strconv.ParseFloat(r[s.Cost], 64); err == nil {
							note = fmt.Sprintf("Model cost $%.2f", dollars)
							if r["estimated"] == "true" {
								note += " (estimated)"
							}
						}
					case r["cost_missing"] != "":
						note = "Model cost: " + whyWords[telemetryOff]
						if fix := s.Fix[telemetryOff]; fix != "" {
							note += " · " + fix
						}
					}
				}
			case "percent":
				if b.Resources != nil {
					if loads := b.Resources.CPU.LoadAverage; len(loads) > 0 {
						note = fmt.Sprintf("Load %v", loads)
					}
				}
			case "ratio":
				total, _ := strconv.Atoi(r["total"])
				if total <= 0 {
					continue
				}
				note = fmt.Sprintf("%g / %d busy", v, total)
				v = 100 * v / float64(total)
			case "free":
				v = 100 - v
				// Only parse the numeric bytes from typed data, never include a mount.
				if sys := b.Resources; sys != nil {
					free := sys.Memory.AvailableBytes
					for _, d := range sys.Disks {
						if r["subsystem"] == "disk "+d.Mount {
							free = d.FreeBytes
							break
						}
					}
					note = resources.HumanBytes(free) + " free"
				}
			case "fraction":
				if r["stale"] == "true" || r["status"] == "stale" {
					expired++
					continue
				}
				v *= 100
				if reset, err := time.Parse(time.RFC3339, r["reset_at"]); err == nil {
					note = "Reset " + reset.Local().Format("Jan 2 15:04")
				}
			default:
				return nil, fmt.Errorf("unknown gauge form %q: check gauges.yaml", s.Form)
			}
			if g.Value != nil && *g.Value <= v {
				continue
			}
			g.Value = &v
			g.Text = note
			g.Level = "ok"
			if slices.Contains(s.Warning, r["pressure"]) || slices.Contains(s.Warning, r["status"]) || r["immune"] != "" && slices.Contains(s.Warning, "immune") {
				g.Level = "warning"
			}
		}
		// No reading: say why, and name the command that fixes it. A warning
		// count: say what the warned rows are. Otherwise a threshold.
		switch {
		case g.Value == nil:
			why := whyNoReading(len(inputs[s.Panel]), off, expired)
			g.Text = whyWords[why]
			if fix := s.Fix[why]; fix != "" {
				g.Text += " · " + fix
			}
		case flagged > 0 && s.WarningText != "":
			g.Text = fmt.Sprintf(s.WarningText, int(flagged))
		case g.Level == "ok" && s.Level != "" && *g.Value > s.Above:
			g.Level = s.Level
		}
		out = append(out, g)
	}
	return out, nil
}

func gaugesPanel() Panel {
	return panel{id: "gauges", build: func(b *Board) PanelView {
		v := PanelView{ID: "gauges", Title: "Gauges", Columns: strings.Fields("id cue label value unit level text detail command"), Collapsed: fmt.Sprintf("%d gauges", len(b.Gauges))}
		for _, g := range b.Gauges {
			n := ""
			if g.Value != nil {
				n = strconv.FormatFloat(*g.Value, 'f', -1, 64)
			}
			v.Rows = append(v.Rows, []string{g.ID, g.Cue, g.Label, n, g.Unit, g.Level, g.Text, g.Detail, g.Command})
		}
		return v
	}}
}

func (b *Board) snapshot() GaugeFile {
	return GaugeFile{SchemaVersion: "bashy-gauges-v1", GeneratedAt: b.GeneratedAt, Gauges: b.Gauges}
}

// WritePageGauges records that the Sprint page service supplied a reading.
// The independent steward duty can refresh gauges on a headless host.
func (b *Board) WritePageGauges() error {
	dir, err := steward.DefaultDir()
	if err != nil {
		return err
	}
	f := b.snapshot()
	f.PageAt = &b.GeneratedAt
	return steward.WriteGaugeFile(dir, f)
}

func (b *Board) WriteGauges() error {
	dir, err := steward.DefaultDir()
	if err != nil {
		return err
	}
	// A duty refresh must neither claim nor erase a recent page reading.
	f := b.snapshot()
	if prior, err := readGaugeFile(dir); err == nil {
		f.PageAt = prior.PageAt
	}
	return steward.WriteGaugeFile(dir, f)
}

func ReadGauges() ([]Gauge, error) {
	dir, err := steward.DefaultDir()
	if err != nil {
		return nil, err
	}
	f, err := readGaugeFile(dir)
	return f.Gauges, err
}

func readGaugeFile(dir string) (GaugeFile, error) {
	data, err := os.ReadFile(filepath.Join(dir, "gauges.json"))
	if err != nil {
		return GaugeFile{}, err
	}
	var f GaugeFile
	if err = json.Unmarshal(data, &f); err != nil {
		return GaugeFile{}, err
	}
	if f.SchemaVersion != "bashy-gauges-v1" {
		return GaugeFile{}, fmt.Errorf("unsupported gauge file: refresh with bashy steward gauges")
	}
	return f, nil
}

func gaugesCommand(sources []Source) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "gauges", Short: "Refresh and show the local Steward gauges", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if sources == nil {
			sources = DefaultSources()
		}
		b, err := Collect(cmd.Context(), Options{All: true, Gauges: true}, sources, nil)
		if err != nil {
			return err
		}
		if err = b.WriteGauges(); err != nil {
			return err
		}
		if err = NotifyStalls(b); err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(b.snapshot())
		}
		for _, g := range b.Gauges {
			n := "—"
			if g.Value != nil {
				n = fmt.Sprintf("%.4g%s", *g.Value, g.Unit)
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s [%s] %s · %s\n", g.Label, n, g.Level, g.Text, g.Command)
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit bashy-gauges-v1")
	return cmd
}
