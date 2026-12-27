package mobileapp

import (
	"math"
	"time"

	"mewossh/assets"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

// MobileSplashState owns the lightweight startup brand transition on Android.
// Headless tests leave it inactive by default so test frames are never blocked.
type MobileSplashState struct {
	Active    bool
	startedAt time.Time
	duration  time.Duration
}

// Start arms the startup splash for the first frame.
func (s *MobileSplashState) Start(skip bool) {
	*s = MobileSplashState{Active: !skip, duration: theme.DurSplash}
}

// StartQuick arms a shorter DurSurface startup transition.
func (s *MobileSplashState) StartQuick(skip bool) {
	*s = MobileSplashState{Active: !skip, duration: theme.DurSurface}
}

// Dismiss removes the splash overlay immediately.
func (s *MobileSplashState) Dismiss() { s.Active = false }

// Render draws the startup transition above the live workbench and returns
// whether it is still visible. Respects ReduceMotion and tap-to-skip.
func (s *MobileSplashState) Render(u *ui.Context, p theme.Palette, skipLabel string) bool {
	if !s.Active {
		return false
	}
	if u.Preferences().ReduceMotion {
		s.Dismiss()
		return false
	}
	dur := s.duration
	if dur <= 0 {
		dur = theme.DurSurface
	}
	progress := mobileOverlayProgress(u.Now(), &s.startedAt, dur)
	if progress >= 1 {
		s.Dismiss()
		return false
	}

	arrival := ui.EaseOut(mobileOverlayPhase(progress, 0, 0.45))
	dissolve := ui.EaseInOut(mobileOverlayPhase(progress, 0.72, 1))
	scale := 0.86 + 0.14*arrival + 0.03*dissolve
	background := p.Chassis
	background.A = 255
	if skipLabel == "" {
		skipLabel = "跳过启动动画"
	}
	ui.Overlay(u, func() {
		cover := ui.ButtonBase(u.Key("mobile-startup-splash")).Absolute().Top(0).Left(0).Fill().ZIndex(120).
			Modal().Label(skipLabel).Background(background).Opacity(1 - dissolve).
			OnClick(s.Dismiss)
		cover.Children(func() {
			ui.Column(u.Key("mobile-splash-brand")).AlignItems(ui.Center).Gap(10).Scale(scale, scale).Children(func() {
				ui.Image(u, assets.AppLogo()).Size(76, 76).Fit(ui.Contain).Role(ui.RoleNone).
					Draw(func(pt *ui.Painter, r ui.Rect) { paintMobileSplashAura(pt, r, p) })
				ui.Text(u, "MewoSSH").FontSize(fontTitle).FontWeight(700).TextColor(p.TextPrimary).SingleLine()
				ui.Box(u.Key("mobile-splash-sheen")).Size(76, 2).MarginTop(6).Draw(func(pt *ui.Painter, r ui.Rect) {
					paintMobileSplashSheen(pt, r, p.Accent, progress)
				})
			})
		})
	})
	u.AnimationFrame()
	return true
}

func paintMobileSplashAura(pt *ui.Painter, mark ui.Rect, p theme.Palette) {
	const radius = 128
	aura := ui.Rect{X: mark.X + mark.W/2 - radius, Y: mark.Y + mark.H/2 - radius, W: 2 * radius, H: 2 * radius}
	strength := float32(0.16)
	if !p.Dark {
		strength = 0.10
	}
	pt.FillRadialGradient(aura, ui.RadialGradient{Radius: radius, Stops: []ui.GradientStop{
		{At: 0, Color: p.Accent.Alpha(strength)},
		{At: 0.55, Color: p.Accent.Alpha(strength * 0.28)},
		{At: 1, Color: p.Accent.Alpha(0)},
	}}, 0)
}

func paintMobileSplashSheen(pt *ui.Painter, r ui.Rect, accent ui.Color, progress float32) {
	rounding := r.H / 2
	pt.Fill(r, accent.Alpha(0.14), rounding)
	if progress <= 0.18 || progress >= 0.68 {
		return
	}
	const width = 32
	t := ui.EaseInOut(mobileOverlayPhase(progress, 0.18, 0.68))
	sheen := ui.Rect{X: r.X - width + (r.W+width)*t, Y: r.Y, W: width, H: r.H}
	clear := accent.Alpha(0)
	pt.Clip(r, rounding, func() {
		pt.FillGradient(sheen, ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
			{At: 0, Color: clear},
			{At: 0.5, Color: accent.Alpha(0.90)},
			{At: 1, Color: clear},
		}}, rounding)
	})
}

// MobileThemeWipeState reveals the live workbench with a 440ms radial wipe
// expanding from the top-right corner when switching between light and dark.
type MobileThemeWipeState struct {
	Active                              bool
	startedAt                           time.Time
	duration                            time.Duration
	fromChassis, fromIsland, fromAccent ui.Color
	toDark                              bool
}

// Trigger captures the outgoing palette before switching appearance.
func (s *MobileThemeWipeState) Trigger(from theme.Palette, toDark, reduceMotion bool) {
	*s = MobileThemeWipeState{}
	if reduceMotion || from.Dark == toDark {
		return
	}
	s.Active = true
	s.duration = theme.DurThemeWipe
	s.fromChassis, s.fromIsland, s.fromAccent = from.Chassis, from.Island, from.Accent
	s.toDark = toDark
}

// Render paints the non-blocking radial theme wipe above the UI while passing
// all touch input directly through to the live destination surface.
func (s *MobileThemeWipeState) Render(u *ui.Context, p theme.Palette) {
	if !s.Active {
		return
	}
	if u.Preferences().ReduceMotion || p.Dark != s.toDark {
		s.Active = false
		return
	}
	dur := s.duration
	if dur <= 0 {
		dur = theme.DurThemeWipe
	}
	progress := mobileOverlayProgress(u.Now(), &s.startedAt, dur)
	if progress >= 1 {
		s.Active = false
		return
	}

	veil := s.fromChassis.Mix(s.fromIsland, 0.22)
	veil.A = 255
	rim := s.fromAccent.MixOklab(p.Accent, 0.65)
	strength := float32(0.22)
	if s.toDark {
		strength = 0.30
	}
	ui.Overlay(u, func() {
		ui.Box(u.Key("mobile-theme-wipe")).Absolute().Top(0).Left(0).Fill().ZIndex(115).
			IgnoreInput(true).AccessHidden(true).Draw(func(pt *ui.Painter, r ui.Rect) {
			paintMobileThemeWipe(pt, r, veil, rim.Alpha(strength), progress)
		})
	})
	u.AnimationFrame()
}

func paintMobileThemeWipe(pt *ui.Painter, r ui.Rect, veil, rim ui.Color, progress float32) {
	sweep := ui.EaseInOut(progress)
	diagonal := float32(math.Hypot(float64(r.W), float64(r.H)))
	radius := diagonal * 1.08 * sweep
	if radius < 0.5/pt.Scale() {
		pt.Fill(r, veil, 0)
		return
	}
	fade := 1 - ui.EaseInOut(mobileOverlayPhase(sweep, 0.85, 1))
	if radius < diagonal {
		cx, cy := r.X+r.W, r.Y
		var mask ui.Path
		mask.MoveTo(r.X, r.Y).LineTo(cx, cy).LineTo(cx, r.Y+r.H).LineTo(r.X, r.Y+r.H).Close()
		const k = 0.55228475
		mask.MoveTo(cx, cy).LineTo(cx, cy+radius).
			CubeTo(cx-k*radius, cy+radius, cx-radius, cy+k*radius, cx-radius, cy).
			Close().FillRule(ui.EvenOdd)
		pt.Clip(r, 0, func() { pt.FillPath(&mask, veil.Alpha(fade)) })
	}
	const glow = 8
	if radius-glow < diagonal {
		edge := radius + glow
		rim = rim.Alpha(fade * ui.EaseOut(mobileOverlayPhase(progress, 0.04, 0.24)))
		pt.FillRadialGradient(r, ui.RadialGradient{
			Center: ui.Point{X: 1}, Radius: edge,
			Stops: []ui.GradientStop{
				{At: max(0, (radius-glow)/edge), Color: rim.Alpha(0)},
				{At: max(0, (radius-1.2)/edge), Color: rim.Alpha(0.48)},
				{At: radius / edge, Color: rim},
				{At: (radius + 1.6) / edge, Color: rim.Alpha(0.42)},
				{At: 1, Color: rim.Alpha(0)},
			},
		}, 0)
	}
}

func mobileOverlayProgress(now time.Time, startedAt *time.Time, duration time.Duration) float32 {
	if startedAt.IsZero() {
		*startedAt = now
	}
	elapsed := now.Sub(*startedAt)
	if elapsed >= duration {
		return 1
	}
	return max(0, float32(elapsed)/float32(duration))
}

func mobileOverlayPhase(progress, start, end float32) float32 {
	return min(1, max(0, (progress-start)/(end-start)))
}

// applyMobilePressMicro attaches tactile press scale (0.965), pressed opacity (0.89),
// and micro color/layout transitions to interactive buttons and chips.
func applyMobilePressMicro(u *ui.Context, el ui.Element) ui.Element {
	el.Transition(theme.TransMicro())
	if el.Pressed() {
		el.Opacity(0.89)
	}
	if !u.Preferences().ReduceMotion {
		target, anim := float32(1), theme.AnimSettingsControl
		if el.Pressed() {
			target, anim = 0.965, theme.AnimPress
		}
		if sc := el.AnimateTo("press-scale", target, anim); sc != 1 && sc > 0.5 {
			el.Scale(sc, sc)
		}
	}
	return el
}

// applyMobileCardPressMicro attaches subtle card press feedback (0.988) and
// micro transitions to tappable cards and list rows.
func applyMobileCardPressMicro(u *ui.Context, el ui.Element) ui.Element {
	el.Transition(theme.TransMicro())
	if !u.Preferences().ReduceMotion {
		target, anim := float32(1), theme.AnimSettingsControl
		if el.Pressed() {
			target, anim = 0.988, theme.AnimPress
		}
		if sc := el.AnimateTo("card-press", target, anim); sc != 1 && sc > 0.5 {
			el.Scale(sc, sc)
		}
	}
	return el
}

// mAnimatedTrack draws a smooth animated progress track aligned with desktop renderThinTrack.
func mAnimatedTrack(u *ui.Context, key string, trackBg, fillColor ui.Color, progress, height float32) ui.Element {
	clamped := min(max(progress, 0), 1)
	radius := height / 2
	if radius < 2 {
		radius = 2
	}
	bar := ui.Row(u.Key(key)).Height(height).FillWidth().Radius(radius).Background(trackBg).Clip().Transition(theme.TransSurface())
	val := clamped
	if !u.Preferences().ReduceMotion {
		val = bar.AnimateTo("track-val", clamped, theme.AnimNormal)
	}
	bar.Children(func() {
		if val > 0.002 {
			ui.Box(u.Key(key + "-fill")).WidthPercent(min(max(val*100, 0), 100)).FillHeight().Radius(radius).
				Background(fillColor).Transition(theme.TransSurface())
		}
	})
	return bar
}

// mNumericText renders numeric text inside a clipped container with rolling-digit
// ContentTransition so animated digits never bleed outside their row bounds.
func mNumericText(u *ui.Context, key, text string) ui.Element {
	var el ui.Element
	ui.Box(u.Key(key + "-clip")).Shrink(0).Clip().Children(func() {
		el = ui.Text(u.Key(key), text).FontFeatures("tnum").SingleLine()
		if !u.Preferences().ReduceMotion {
			el.ContentTransition(ui.ContentTransition{Numeric: true})
		}
	})
	return el
}

// mStepText renders phase/step copy with smooth crossfade content transitions.
func mStepText(u *ui.Context, key, text string) ui.Element {
	el := ui.Text(u.Key(key), text)
	if !u.Preferences().ReduceMotion {
		el.ContentTransition(ui.ContentTransition{})
	}
	return el
}
