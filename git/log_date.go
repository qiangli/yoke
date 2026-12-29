package git

import (
	"strconv"
	"strings"
	"time"

	"github.com/ncruces/go-strftime"
)

// Use one clock reading for the whole walk, including both signatures.
type logDate struct {
	mode string
	now  time.Time
}

func (d logDate) render(when time.Time) string {
	switch d.mode {
	case "raw":
		return strconv.FormatInt(when.Unix(), 10) + when.Format(" -0700")
	case "short":
		return when.Format(time.DateOnly)
	case "iso", "iso8601":
		return when.Format("2006-01-02 15:04:05 -0700")
	case "relative":
		return d.relative(when)
	case "human":
		return d.human(when)
	}
	if f, ok := strings.CutPrefix(d.mode, "format:"); ok {
		// Git records an offset but no zone name. Preserve escaped %%Z.
		if strings.Contains(f, "%Z") {
			f = strings.NewReplacer("%%", "%%", "%Z", "").Replace(f)
		}
		return strftime.Format(f, when)
	}
	return when.Format(gitDefaultDate)
}

func (d logDate) human(when time.Time) string {
	now := d.now
	if now.Year() != when.Year() {
		return when.Format("Jan 2 2006")
	}
	days := now.YearDay() - when.YearDay()
	if days == 0 {
		return d.relative(when)
	}
	if days > 0 && days < 5 {
		_, local := now.Zone()
		_, zone := when.Zone()
		if local != zone {
			return when.Format("Mon 15:04 -0700")
		}
		return when.Format("Mon 15:04")
	}
	return when.Format("Mon Jan 2 15:04")
}

// Git rounds at each unit transition and uses weeks up to ten weeks.
func (d logDate) relative(when time.Time) string {
	n := d.now.Unix() - when.Unix()
	if n < 0 {
		return "in the future"
	}
	units := func(n int64, unit string) string {
		if n != 1 {
			unit += "s"
		}
		return strconv.FormatInt(n, 10) + " " + unit
	}
	if n < 90 {
		return units(n, "second") + " ago"
	}
	n = (n + 30) / 60
	if n < 90 {
		return units(n, "minute") + " ago"
	}
	n = (n + 30) / 60
	if n < 36 {
		return units(n, "hour") + " ago"
	}
	days := (n + 12) / 24
	if days < 14 {
		return units(days, "day") + " ago"
	}
	if days < 70 {
		return units((days+3)/7, "week") + " ago"
	}
	if days < 365 {
		return units((days+15)/30, "month") + " ago"
	}
	if days < 5*365 {
		months := (days*12 + 182) / 365
		years := units(months/12, "year")
		if months%12 != 0 {
			years += ", " + units(months%12, "month")
		}
		return years + " ago"
	}
	return units((days+182)/365, "year") + " ago"
}
