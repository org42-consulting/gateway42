package web

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

var chartFrom = time.Date(2027, 1, 14, 10, 0, 0, 0, time.UTC)

// chartOf draws one series, one value per 5 minutes.
func chartOf(opts ChartOpts, values ...float64) string {
	s := ChartSeries{Name: "CPU"}
	for i, v := range values {
		s.Points = append(s.Points, ChartPoint{At: chartFrom.Add(time.Duration(i) * 5 * time.Minute), V: v})
	}
	if opts.To.IsZero() {
		opts.From, opts.To = chartFrom, chartFrom.Add(24*time.Hour)
	}
	opts.Step = 5 * time.Minute
	return string(lineChart(opts, s))
}

// linePath is the d attribute of the chart's only line.
func linePath(t *testing.T, chart string) string {
	t.Helper()
	m := regexp.MustCompile(`<path class="chart-line[^"]*"[^>]* d="([^"]*)"`).FindStringSubmatch(chart)
	if m == nil {
		t.Fatalf("no line in %s", chart)
	}
	return m[1]
}

func TestLineChartBreaksAtUnknown(t *testing.T) {
	c := chartOf(ChartOpts{Title: "CPU", Unit: "%", Max: 100}, 10, -1, 20, 30)
	if d := linePath(t, c); strings.Count(d, "M") != 2 {
		t.Errorf("path %q, want two pieces around the unknown reading", d)
	}
	if strings.Contains(c, "NaN") || strings.Contains(c, "Inf") {
		t.Errorf("chart has a broken number: %s", c)
	}
}

// A bucket with no rows at all (gateway42 was not running) is a gap too.
func TestLineChartBreaksAtMissingBuckets(t *testing.T) {
	s := ChartSeries{Name: "CPU", Points: []ChartPoint{
		{At: chartFrom, V: 10}, {At: chartFrom.Add(5 * time.Minute), V: 11},
		{At: chartFrom.Add(3 * time.Hour), V: 12}, {At: chartFrom.Add(3*time.Hour + 5*time.Minute), V: 13}}}
	c := string(lineChart(ChartOpts{Title: "CPU", Max: 100, From: chartFrom, To: chartFrom.Add(24 * time.Hour), Step: 5 * time.Minute}, s))
	if d := linePath(t, c); strings.Count(d, "M") != 2 {
		t.Errorf("path %q, want the line to break over the missing hours", d)
	}
}

func TestLineChartEscapesTitle(t *testing.T) {
	c := chartOf(ChartOpts{Title: "<x>", Max: 100}, 1, 2)
	if !strings.Contains(c, `aria-label="&lt;x&gt;"`) || strings.Contains(c, "<x>") {
		t.Errorf("title not escaped: %s", c)
	}
}

func TestLineChartScale(t *testing.T) {
	if c := chartOf(ChartOpts{Title: "CPU", Unit: "%", Max: 100}, 50); !strings.Contains(c, ">100%<") || !strings.Contains(c, ">50%<") || !strings.Contains(c, ">0%<") {
		t.Errorf("a percentage runs from 0 to 100: %s", c)
	}
	// Without a Max the axis ends on a round number above the largest value.
	if c := chartOf(ChartOpts{Title: "Speed", Unit: " tok/s"}, 12, 37.5); !strings.Contains(c, ">40 tok/s<") {
		t.Errorf("largest value 37.5 should give an axis to 40: %s", c)
	}
	for _, tc := range []struct{ v, want float64 }{{0, 2}, {0.4, 2}, {2, 2}, {2.1, 4}, {37.5, 40}, {96, 100}, {101, 120}, {1234, 1600}} {
		if got := niceMax(tc.v); got != tc.want {
			t.Errorf("niceMax(%g) = %g, want %g", tc.v, got, tc.want)
		}
	}
}

// The readout writes times as the axis does, on the box's clock.
func TestLineChartCarriesItsClock(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	c := chartOf(ChartOpts{Title: "CPU", Max: 100, From: chartFrom.In(cet), To: chartFrom.Add(24 * time.Hour).In(cet)}, 1, 2)
	if !strings.Contains(c, `data-clock="3600"`) || !strings.Contains(c, ">12:00<") {
		t.Errorf("want the box's UTC offset and local hours: %s", c)
	}
}

// The console's pages carry no style attributes (README, "Front end").
func TestLineChartHasNoInlineStyle(t *testing.T) {
	if c := chartOf(ChartOpts{Title: "CPU", Max: 100}, 1, 2); strings.Contains(c, "style=") {
		t.Errorf("inline style in %s", c)
	}
}

func TestLineChartWithNothingKnown(t *testing.T) {
	c := chartOf(ChartOpts{Title: "GPU", Unit: "%", Max: 100}, -1, -1)
	if strings.Contains(c, "<svg") || !strings.Contains(c, "Nothing recorded in this period.") {
		t.Errorf("a chart without a known value: %s", c)
	}
}

// The figures under the title say what the line shows without hovering.
func TestLineChartSaysAverageAndHighest(t *testing.T) {
	c := chartOf(ChartOpts{Title: "CPU", Unit: "%", Max: 100}, 10, -1, 20, 60)
	if !strings.Contains(c, "average 30%, highest 60%") {
		t.Errorf("summary missing: %s", c)
	}
}
