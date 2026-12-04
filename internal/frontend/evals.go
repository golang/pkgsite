// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// The evaluations page, which displays signals for
// package and module quality.

package frontend

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/safehtml"
	"github.com/google/safehtml/uncheckedconversions"
	"golang.org/x/pkgsite/internal"
	"golang.org/x/pkgsite/internal/evals"
	"golang.org/x/pkgsite/internal/fetchdatasource"
	"golang.org/x/pkgsite/internal/frontend/serrors"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

type evalsDetails struct {
	Evals           []evals.Eval
	Downloads30d    int64
	WeeklyDownloads []internal.WeeklyDownloads
	DownloadsChart  *downloadsChart
}

// downloadsChart holds the rendered SVG sparkline and sparse axis labels
// for the weekly downloads chart.
type downloadsChart struct {
	SVG       safehtml.HTML
	AriaLabel string
	MaxLabel  string
	StartDate string
	EndDate   string
}

func fetchEvalsDetails(ctx context.Context, ds internal.DataSource, um *internal.UnitMeta) (*evalsDetails, error) {
	if _, ok := ds.(*fetchdatasource.FetchDataSource); ok {
		// FetchDataSource does not support the evals page.
		return nil, serrors.DatasourceNotSupportedError()
	}
	es, md, err := evals.Fetch(ctx, ds, um)
	if err != nil {
		return nil, err
	}
	details := &evalsDetails{Evals: es}
	if md != nil {
		details.Downloads30d = md.Downloads30d
		details.WeeklyDownloads = md.Weekly
		details.DownloadsChart = makeDownloadsChart(md.Weekly)
	}
	return details, nil
}

// makeDownloadsChart computes SVG polyline/polygon coordinates and sparse axis
// labels for a weekly downloads sparkline chart, similar to pub.dev's weekly
// downloads chart. It returns nil if weekly is empty.
func makeDownloadsChart(weekly []internal.WeeklyDownloads) *downloadsChart {
	if len(weekly) == 0 {
		return nil
	}
	const (
		width     = 320
		height    = 80
		padX      = 4.0
		padTop    = 6.0
		padBottom = 6.0
		plotW     = float64(width) - 2*padX
		plotH     = float64(height) - padTop - padBottom
	)

	var maxDL int64
	for _, w := range weekly {
		maxDL = max(maxDL, w.Downloads)
	}
	scaleMax := max(maxDL, 1)

	pts := make([]string, len(weekly))
	for i, w := range weekly {
		var x float64
		if len(weekly) == 1 {
			x = padX + plotW/2
		} else {
			x = padX + float64(i)*plotW/float64(len(weekly)-1)
		}
		dl := max(0, w.Downloads)
		y := padTop + plotH - (float64(dl)/float64(scaleMax))*plotH
		pts[i] = fmt.Sprintf("%.1f,%.1f", x, y)
	}

	firstX := padX
	lastX := padX + plotW
	if len(weekly) == 1 {
		firstX = padX + plotW/2
		lastX = firstX
	}
	baseY := padTop + plotH
	linePoints := strings.Join(pts, " ")
	areaPoints := fmt.Sprintf("%s %.1f,%.1f %.1f,%.1f", linePoints, lastX, baseY, firstX, baseY)

	maxLabel := message.NewPrinter(language.English).Sprint(maxDL)
	var ariaLabel string
	if len(weekly) == 1 {
		ariaLabel = fmt.Sprintf("Weekly downloads over the past week, peak %s", maxLabel)
	} else {
		ariaLabel = fmt.Sprintf("Weekly downloads over the past %d weeks, peak %s", len(weekly), maxLabel)
	}

	const dateFormat = "Jan 2, 2006"
	var startDate, endDate string
	if first := weekly[0].WeekStart; !first.IsZero() {
		startDate = first.Format(dateFormat)
	}
	if len(weekly) > 1 {
		if last := weekly[len(weekly)-1].WeekStart; !last.IsZero() {
			endDate = last.Format(dateFormat)
		}
	}

	svg := fmt.Sprintf(
		`<svg class="DownloadsChart-svg" viewBox="0 0 %d %d" width="%d" height="%d" aria-hidden="true">`+
			`<polygon class="DownloadsChart-area" points="%s"></polygon>`+
			`<polyline class="DownloadsChart-line" points="%s"></polyline>`+
			`</svg>`,
		width, height, width, height, areaPoints, linePoints,
	)

	return &downloadsChart{
		// Safe: safehtml/template rejects actions inside SVG element attributes,
		// and svg interpolates only integer/float literals derived from constants
		// and finite download counts.
		SVG:       uncheckedconversions.HTMLFromStringKnownToSatisfyTypeContract(svg),
		AriaLabel: ariaLabel,
		MaxLabel:  maxLabel,
		StartDate: startDate,
		EndDate:   endDate,
	}
}
