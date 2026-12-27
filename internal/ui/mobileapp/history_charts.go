package mobileapp

import (
	"fmt"
	"math"
	"time"

	"mewossh/internal/core"
	mewosftp "mewossh/internal/sftp"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

const (
	maxMetricHistoryPoints = 400
	maxMetricHistoryAge    = 15 * time.Minute
)

// MetricPoint stores one telemetry sample with -1 marking missing series.
// Index order: 0=CPU%, 1=Mem%, 2=Disk%, 3=NetRx B/s, 4=NetTx B/s.
type MetricPoint struct {
	At     time.Time
	Values [5]float64
}

// MetricHistory retains up to 400 telemetry points across a 15-minute sliding window.
type MetricHistory struct {
	Points []MetricPoint
	Window int // 0: 1m, 1: 5m, 2: 15m
}

// Add appends one snapshot sample and trims points beyond 400 items or 15 minutes.
func (h *MetricHistory) Add(m core.HostMetricsSnapshot, at time.Time) {
	if m.Unsupported {
		return
	}
	pt := MetricPoint{At: at, Values: [5]float64{-1, -1, -1, -1, -1}}
	if m.CPUAvailable {
		pt.Values[0] = m.CPUPercent
	}
	if m.MemTotalBytes > 0 {
		pt.Values[1] = 100 * float64(m.MemUsedBytes) / float64(m.MemTotalBytes)
	}
	if m.DiskTotalBytes > 0 {
		pt.Values[2] = m.DiskUsedPct
	}
	if m.NetRateReady {
		pt.Values[3] = float64(m.NetRxBps)
		pt.Values[4] = float64(m.NetTxBps)
	}
	pts := h.Points
	for len(pts) > 0 && (len(pts) >= maxMetricHistoryPoints || at.Sub(pts[0].At) > maxMetricHistoryAge) {
		pts = pts[1:]
	}
	h.Points = append(pts, pt)
}

// WindowPoints slices points within the currently selected 1m / 5m / 15m time window.
func (h *MetricHistory) WindowPoints() (points []MetricPoint, start, end time.Time) {
	if len(h.Points) == 0 {
		return nil, time.Time{}, time.Time{}
	}
	winIdx := h.Window
	if winIdx < 0 || winIdx > 2 {
		winIdx = 0
	}
	end = h.Points[len(h.Points)-1].At
	start = end.Add(-time.Duration([]int{1, 5, 15}[winIdx]) * time.Minute)
	pts := h.Points
	for len(pts) > 0 && pts[0].At.Before(start) {
		pts = pts[1:]
	}
	return pts, start, end
}

func formatMobileNetRate(bps float64) string {
	if bps < 0 || math.IsNaN(bps) {
		return "—"
	}
	return mewosftp.FormatIECBytes(int64(bps)) + "/s"
}

func (c *Controller) renderMobileHistoryCharts(u *ui.Context, p theme.Palette, sess *Session, prefix string) {
	if sess == nil {
		return
	}
	h := &sess.MetricHistory
	if h.Window < 0 || h.Window > 2 {
		h.Window = 0
	}
	mSegmented(u, p, prefix+"-win", []string{c.tr("1 分钟"), c.tr("5 分钟"), c.tr("15 分钟")}, &h.Window)

	points, start, end := h.WindowPoints()
	if len(points) == 0 {
		ui.Row(u.Key(prefix+"-empty")).FillWidth().Padding(14).Radius(radiusInner).
			Background(p.SubSheet).Border(hairline, p.BorderSubtle).Justify(ui.Center).Children(func() {
			ui.Text(u, c.tr("等待首次采样")).FontSize(fontCaption).TextColor(p.TextMuted)
		})
		return
	}

	seriesNames := []string{"CPU", c.tr("内存"), c.tr("磁盘"), c.tr("下行"), c.tr("上行")}
	seriesColors := []ui.Color{p.Accent, ui.Hex("#8A91EB"), ui.Hex("#D59038"), p.Live, p.Accent}
	span := float32(end.Sub(start))
	if span <= 0 {
		span = 1
	}

	for i, name := range seriesNames {
		seriesIdx := i
		ink := seriesColors[seriesIdx]
		formatVal := func(v float64) string {
			if v < 0 || math.IsNaN(v) {
				return "—"
			}
			if seriesIdx >= 3 {
				return formatMobileNetRate(v)
			}
			return fmt.Sprintf("%.1f%%", v)
		}

		peak := -1.0
		for _, pt := range points {
			if pt.Values[seriesIdx] > peak {
				peak = pt.Values[seriesIdx]
			}
		}
		maxValue := 100.0
		if seriesIdx >= 3 {
			maxValue = max(1, peak)
		}
		liveVal := points[len(points)-1].Values[seriesIdx]

		ui.Column(u.Key(prefix+"-card-"+itoa(seriesIdx))).FillWidth().Padding(10, 12).Gap(6).
			Radius(radiusInner).Background(p.SubSheet).Border(hairline, p.BorderSubtle).
			Transition(theme.TransSurface()).Children(func() {
			ui.Row(u.Key(prefix+"-hdr-"+itoa(seriesIdx))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(u, name).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
				mNumericText(u, prefix+"-live-"+itoa(seriesIdx), formatVal(liveVal)).
					FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(ink)
				ui.Spacer(u)
				ui.Text(u, c.tr("峰值")).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
				mNumericText(u, prefix+"-peak-"+itoa(seriesIdx), formatVal(peak)).
					FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
			})

			ptsCopy := points
			ui.Box(u.Key(prefix+"-canvas-"+itoa(seriesIdx))).FillWidth().Height(66).Draw(func(canvas *ui.Painter, r ui.Rect) {
				// 3 horizontal guide lines (top, mid, bottom)
				for j := 0; j < 3; j++ {
					y := r.Y + float32(j)*r.H/2
					canvas.Line(r.X, y, r.X+r.W, y, hairline, p.BorderSubtle)
				}
				segment := make([][2]float32, 0, len(ptsCopy))
				flush := func() {
					if len(segment) > 1 {
						canvas.StrokePolyline(segment, 1.8, ink)
					} else if len(segment) == 1 {
						canvas.Fill(ui.Rect{X: segment[0][0] - 2, Y: segment[0][1] - 2, W: 4, H: 4}, ink, 2)
					}
					segment = segment[:0]
				}
				var last time.Time
				for _, pt := range ptsCopy {
					v := pt.Values[seriesIdx]
					if v < 0 || math.IsNaN(v) {
						flush()
						continue
					}
					if len(segment) > 0 && pt.At.Sub(last) >= 10*time.Second {
						flush()
					}
					x := r.X + 2 + (r.W-4)*float32(pt.At.Sub(start))/span
					y := r.Y + 2 + (r.H-4)*(1-float32(min(1, v/maxValue)))
					segment = append(segment, [2]float32{x, y})
					last = pt.At
				}
				flush()
			})

			ui.Row(u.Key(prefix+"-ts-"+itoa(seriesIdx))).FillWidth().Children(func() {
				ui.Text(u, start.Format("15:04:05")).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
				ui.Spacer(u)
				ui.Text(u, end.Format("15:04:05")).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
			})
		})
	}
}
