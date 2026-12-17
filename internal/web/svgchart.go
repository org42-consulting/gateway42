package web

import (
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
	"time"
)

// Line charts as inline SVG, drawn on the server: the console has to work
// without the internet, so there is no chart library. The SVG stretches to
// its card (preserveAspectRatio="none" with strokes that do not scale) and
// the axis labels sit outside it, so text keeps its size at every width.
// static/js/charts.js adds the readout under the pointer from data-pts.

// ChartPoint is one value; V < 0 is unknown, and the line breaks there.
type ChartPoint struct {
	At time.Time
	V  float64
}

// ChartSeries is one line. Class "is-ref" draws it as a limit, not as data.
type ChartSeries struct {
	Name, Class string
	Points      []ChartPoint // oldest first
}

// ChartOpts is what a chart shows. Of names what the chart is about for a
// screen reader when the heading above it does that for the eye. Step is the
// time between points: a longer hole breaks the line, because nothing was
// recorded in it.
type ChartOpts struct {
	Title, Of, Unit string
	Max             float64 // 0 = a round number at or above the largest value
	From, To        time.Time
	Step            time.Duration
}

const chartW, chartH = 600.0, 160.0

func lineChart(opts ChartOpts, series ...ChartSeries) template.HTML {
	esc := template.HTMLEscapeString
	label := opts.Title
	if opts.Of != "" {
		label += ", " + opts.Of
	}
	var sum, high, largest float64
	known := 0
	for i, s := range series {
		for _, p := range s.Points {
			if !(p.V >= 0) { // also NaN
				continue
			}
			largest = math.Max(largest, p.V)
			if i == 0 {
				known++
				sum += p.V
				high = math.Max(high, p.V)
			}
		}
	}

	var b strings.Builder
	b.WriteString(`<figure class="chart"><figcaption class="chart-cap"><span class="chart-title">` + esc(opts.Title) + `</span>`)
	period := opts.To.Sub(opts.From)
	if known == 0 || period <= 0 {
		b.WriteString(`</figcaption><p class="chart-none">Nothing recorded in this period.</p></figure>`)
		return template.HTML(b.String())
	}
	fmt.Fprintf(&b, `<span class="chart-sum">average %s, highest %s</span></figcaption>`,
		esc(chartValue(sum/float64(known), opts.Unit)), esc(chartValue(high, opts.Unit)))

	top := opts.Max
	if top <= 0 {
		top = niceMax(largest)
	}
	fmt.Fprintf(&b, `<div class="chart-plot"><div class="chart-y" aria-hidden="true"><span>%s</span><span>%s</span><span>%s</span></div>`,
		esc(chartValue(top, opts.Unit)), esc(chartValue(top/2, opts.Unit)), esc(chartValue(0, opts.Unit)))
	_, clock := opts.From.Zone() // the readout shows the box's time, as the axis does
	fmt.Fprintf(&b, `<div class="chart-area" data-from="%d" data-span="%d" data-clock="%d" data-unit="%s">`,
		opts.From.Unix(), int64(period/time.Second), clock, esc(opts.Unit))
	fmt.Fprintf(&b, `<svg viewBox="0 0 %g %g" preserveAspectRatio="none" role="img" tabindex="0" aria-label="%s">`, chartW, chartH, esc(label))
	fmt.Fprintf(&b, `<path class="chart-grid" d="m0 0h%gm-%g %gh%gm-%g %gh%g"/>`, chartW, chartW, chartH/2, chartW, chartW, chartH/2, chartW)
	for _, s := range series {
		d, pts := chartPath(s.Points, opts, top)
		if d == "" {
			continue
		}
		class := "chart-line"
		if s.Class != "" {
			class += " " + s.Class
		}
		fmt.Fprintf(&b, `<path class="%s" data-name="%s" data-pts="%s" d="%s"/>`, esc(class), esc(s.Name), pts, d)
	}
	b.WriteString(`</svg></div><svg class="chart-x" aria-hidden="true">`)
	for _, t := range chartTicks(opts.From, opts.To) {
		fmt.Fprintf(&b, `<text x="%.2f%%" y="16">%s</text>`, t.pos*100, esc(t.label))
	}
	b.WriteString(`</svg></div>`)
	if len(series) > 1 {
		b.WriteString(`<ul class="chart-legend">`)
		for _, s := range series {
			fmt.Fprintf(&b, `<li class="%s">%s</li>`, esc(s.Class), esc(s.Name))
		}
		b.WriteString(`</ul>`)
	}
	b.WriteString(`</figure>`)
	return template.HTML(b.String())
}

// chartPath is the line's d attribute, one piece per unbroken run, and its
// known points as "seconds:value" for the readout. A run of one point is a
// zero-length piece, which the round line cap draws as a dot.
func chartPath(points []ChartPoint, opts ChartOpts, top float64) (d, pts string) {
	var path, data strings.Builder
	period := opts.To.Sub(opts.From).Seconds()
	run := 0
	var prev time.Time
	end := func() {
		if run == 1 {
			path.WriteString("h0")
		}
		run = 0
	}
	for _, p := range points {
		if !(p.V >= 0) {
			end()
			continue
		}
		if run > 0 && opts.Step > 0 && p.At.Sub(prev) > opts.Step*3/2 {
			end()
		}
		sec := math.Min(math.Max(p.At.Sub(opts.From).Seconds(), 0), period)
		op := "L"
		if run == 0 {
			op = "M"
		}
		fmt.Fprintf(&path, "%s%.1f %.1f", op, sec/period*chartW, chartH-math.Min(p.V/top, 1)*chartH)
		if data.Len() > 0 {
			data.WriteByte(' ')
		}
		data.WriteString(strconv.Itoa(int(sec)) + ":" + strconv.FormatFloat(math.Round(p.V*100)/100, 'f', -1, 64))
		run++
		prev = p.At
	}
	end()
	return path.String(), data.String()
}

// niceMax is the top of an axis for values up to v: a round number whose half
// is round too, and at least 2 so that a count of one is not a full chart.
func niceMax(v float64) float64 {
	for _, n := range []float64{2, 4, 6, 8, 10} {
		if v <= n {
			return n
		}
	}
	mag := math.Pow(10, math.Floor(math.Log10(v)))
	for _, n := range []float64{1, 1.2, 1.6, 2, 2.4, 3, 4, 5, 6, 8} {
		if v <= n*mag {
			return n * mag
		}
	}
	return 10 * mag
}

// chartValue writes a value with its unit: whole percentages, and one decimal
// where a number below 100 has one.
func chartValue(v float64, unit string) string {
	if unit == "%" || v >= 100 {
		return fmt.Sprintf("%.0f%s", v, unit)
	}
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + unit
}

type chartTick struct {
	pos   float64 // 0 to 1 across the chart
	label string
}

// chartTicks marks every six hours of a day, or every midnight of a longer
// period, leaving out a label that would hang over an edge.
func chartTicks(from, to time.Time) []chartTick {
	hours, layout := 6, "15:04"
	if to.Sub(from) > 48*time.Hour {
		hours, layout = 24, "Mon 2"
	}
	y, m, d := from.Date()
	var out []chartTick
	for h := 0; ; h += hours {
		t := time.Date(y, m, d, h, 0, 0, 0, from.Location())
		if !t.Before(to) {
			return out
		}
		if pos := float64(t.Sub(from)) / float64(to.Sub(from)); pos >= .03 && pos <= .97 {
			out = append(out, chartTick{pos, t.Format(layout)})
		}
	}
}
