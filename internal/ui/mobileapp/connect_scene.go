package mobileapp

import (
	"time"

	"mewossh/assets"
	"mewossh/internal/core"
	"mewossh/internal/monitor"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

const (
	mobileConnectingSceneWidth  = 320
	mobileConnectingSceneHeight = 140
	mobileConnectingSceneLoop   = 2600 * time.Millisecond
)

func decodeMobileConnectCat() *ui.Bitmap {
	bitmap, err := ui.DecodeBitmap(assets.ConnectCatWebP())
	if err != nil {
		panic("decode embedded connection illustration: " + err.Error())
	}
	return bitmap
}

func renderMobileConnectingScene(u *ui.Context, palette theme.Palette) {
	reduceMotion := u.Preferences().ReduceMotion
	art := ui.Box(u.Key("mobile-connect-scene")).FillWidth().MaxWidth(mobileConnectingSceneWidth).Height(mobileConnectingSceneHeight)
	// Keep the decoded bitmap scoped to the connecting card lifecycle via ui.Local.
	connectCat := *ui.Local(art, "illustration", decodeMobileConnectCat)
	started := *ui.Local(art, "started", u.Now)
	art.Draw(func(p *ui.Painter, r ui.Rect) {
		w, h := connectCat.Size()
		fit := min(r.W/float32(w), r.H/float32(h))
		if fit <= 0 {
			return
		}
		imageW, imageH := float32(w)*fit, float32(h)*fit
		bounds := ui.Rect{X: r.X + (r.W-imageW)/2, Y: r.Y + (r.H-imageH)/2, W: imageW, H: imageH}
		p.Image(connectCat, bounds, ui.Contain)
		if reduceMotion {
			return
		}

		// Paint-only 30fps loop aligned with desktop connect_scene.go.
		p.AnimationFrameRate(30)
		phase := float32(p.Now().Sub(started)%mobileConnectingSceneLoop) / float32(mobileConnectingSceneLoop)
		paintMobileConnectSignal(p, bounds, palette.Live, phase)
	})
}

// Signal coordinates match the canonical 1900x828 artwork patch cable and server LED.
func paintMobileConnectSignal(p *ui.Painter, r ui.Rect, live ui.Color, phase float32) {
	scale := r.W / mobileConnectingSceneWidth
	dot := func(x, y, diameter float32, color ui.Color) {
		d := diameter * scale
		p.Fill(ui.Rect{X: r.X + r.W*x/1900 - d/2, Y: r.Y + r.H*y/828 - d/2, W: d, H: d}, color, d/2)
	}
	core := live.Mix(ui.RGB(215, 255, 245), 0.56)
	for i := 1; i >= 0; i-- {
		t := (phase - 0.04 - float32(i)*0.055) / 0.66
		if t <= 0 || t >= 1 {
			continue
		}
		fade := min(t*10, (1-t)*10, 1) * (1 - float32(i)*0.55)
		s := 1 - t
		a, b, c, d := s*s*s, 3*s*s*t, 3*s*t*t, t*t*t
		x := 924*a + 1115*b + 1420*c + 1526*d
		y := 745*a + 812*b + 787*c + 692*d
		dot(x, y, 8, live.Alpha(fade*0.23))
		dot(x, y, 3.5-float32(i)*0.8, core.Alpha(fade))
	}
	if arrival := max(0, min((phase-0.67)/0.08, (0.94-phase)/0.19)); arrival > 0 {
		dot(1736, 617, 13, live.Alpha(arrival*0.22))
		dot(1736, 617, 5.5, live.Alpha(arrival*0.55))
		dot(1736, 617, 3, core.Alpha(arrival*0.88))
	}
}

func (c *Controller) connectionRouteLabel(conn core.Connection) string {
	var proxyName string
	if conn.ProxyID != "" {
		for _, prx := range c.Proxies {
			if prx.ID == conn.ProxyID {
				proxyName = prx.Name
				break
			}
		}
	}
	raw := monitor.FormatConnectionPath(conn, proxyName)
	if raw == "直连" {
		return c.tr("直连")
	}
	return c.MaskText(raw, conn.Username)
}

func (c *Controller) renderMobileConnectingStage(u *ui.Context, p theme.Palette, sess *Session) {
	stage := ui.Column(u.Key("m-connect-stage-"+sess.ID)).Absolute().Top(0).Left(0).Right(0).Bottom(0).
		Justify(ui.Center).AlignItems(ui.Center).Padding(16).Background(TerminalViewportColor(p, c.Prefs))
	stage.Children(func() {
		card := ui.Column(u.Key("m-connect-card-"+sess.ID)).FillWidth().MaxWidth(378).Padding(18, 20).Gap(12).
			Radius(radiusCard).Background(p.SubSheet).Border(hairline, p.BorderIsland).AlignItems(ui.Center)
		if !u.Preferences().ReduceMotion {
			card.Transition(theme.TransModalPanel())
		}
		card.Children(func() {
			ui.Column(u.Key("m-connect-head-"+sess.ID)).FillWidth().Gap(3).AlignItems(ui.Center).Children(func() {
				ui.Text(u, c.MaskText(sess.Title, sess.ConnCfg.Username)).FontSize(fontTitle).FontWeight(600).
					TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				ui.Text(u, c.MaskEndpoint(sess.ConnCfg)).FontSize(fontCaption).Font(theme.ContextMono(u)).
					TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
				if route := c.connectionRouteLabel(sess.ConnCfg); route != "" {
					ui.Text(u, route).FontSize(fontCaption).TextColor(p.TextMuted).TextAlign(ui.Center).MaxLines(2)
				}
			})

			renderMobileConnectingScene(u, p)

			step := sess.StepText
			if step == "" {
				step = c.tr("正在建立 SSH 连接…")
			}
			mStepText(u, "m-connect-step-"+sess.ID, step).FillWidth().FontSize(fontBody).FontWeight(600).
				TextAlign(ui.Center).TextColor(p.TextPrimary)

			mAnimatedTrack(u, "m-connect-track-"+sess.ID, p.BorderSubtle, p.Live, sess.ConnectProgress, 4)

			if mSecondaryBtn(u, p, "m-cancel-dial-"+sess.ID, c.tr("取消连接"), false).FillWidth().Clicked() {
				c.CancelDialSession(sess)
			}
		})
	})
}

func (c *Controller) renderMobileDisconnectedStage(u *ui.Context, p theme.Palette, sess *Session) {
	stage := ui.Column(u.Key("m-disc-stage-"+sess.ID)).Absolute().Top(0).Left(0).Right(0).Bottom(0).
		Justify(ui.Center).AlignItems(ui.Center).Padding(16).Background(TerminalViewportColor(p, c.Prefs))
	stage.Children(func() {
		card := ui.Column(u.Key("m-disc-card-"+sess.ID)).FillWidth().MaxWidth(378).Padding(18, 20).Gap(12).
			Radius(radiusCard).Background(p.SubSheet).Border(hairline, p.BorderIsland)
		if !u.Preferences().ReduceMotion {
			card.Transition(theme.TransModalPanel())
		}
		card.Children(func() {
			statusTitle := c.tr("连接已断开")
			statusColor := p.Vermilion
			statusIcon := theme.IconAlert
			if sess.ConnectCancelled {
				statusTitle = c.tr("已取消连接")
				statusColor = p.TextPrimary
				statusIcon = theme.IconInfo
			}
			ui.Row(u.Key("m-disc-title-row-"+sess.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Icon(u, statusIcon).FontSize(18).TextColor(statusColor)
				ui.Text(u, statusTitle).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(statusColor).SingleLine()
			})

			ui.Column(u.Key("m-disc-meta-"+sess.ID)).FillWidth().Gap(2).Children(func() {
				ui.Text(u, c.MaskText(sess.Title, sess.ConnCfg.Username)).FontSize(fontBody).FontWeight(500).
					TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				ui.Text(u, c.MaskEndpoint(sess.ConnCfg)).FontSize(fontCaption).Font(theme.ContextMono(u)).
					TextColor(p.TextMuted).SingleLine().Ellipsis("…")
			})

			if sess.ErrorMsg != "" {
				ui.Column(u.Key("m-disc-err-box-"+sess.ID)).FillWidth().Padding(8, 10).Radius(radiusInner).
					Background(p.Island).Border(hairline, p.BorderSubtle).Children(func() {
					ui.Text(u, c.MaskText(sess.ErrorMsg, sess.ConnCfg.Username)).FillWidth().
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(4)
				})
			}

			// Live auto-reconnect countdown block
			if !sess.ReconnectAt.IsZero() && !sess.AutoReconnectStopped {
				if left := time.Until(sess.ReconnectAt); left > 0 {
					sec := int((left + time.Second - 1) / time.Second)
					if sec < 1 {
						sec = 1
					}
					u.After(min(left, time.Second))
					ui.Row(u.Key("m-disc-reconn-row-"+sess.ID)).FillWidth().Padding(8, 10).Gap(8).Radius(radiusInner).
						Background(p.Island).Border(hairline, p.BorderSubtle).AlignItems(ui.Center).Children(func() {
						ui.Spinner(u.Key("m-disc-reconn-spin-"+sess.ID)).Size(12, 12).TextColor(p.Accent).Shrink(0)
						ui.Row(u.Key("m-disc-reconn-cd-wrap-"+sess.ID)).Grow(1).MinWidth(0).Clip().AlignItems(ui.Center).Children(func() {
							cd := ui.Text(u.Key("m-disc-reconn-cd-"+sess.ID), c.trf("将在 %d 秒后自动重连 (%d/%d)", sec, sess.Retries, len(mobileReconnectDelays))).
								FillWidth().MinWidth(0).FontFeatures("tnum").FontSize(fontCaption).FontWeight(500).
								TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
							if !u.Preferences().ReduceMotion {
								cd.ContentTransition(ui.ContentTransition{Numeric: true})
							}
						})
					})
					if mSecondaryBtn(u, p, "m-stop-reconn-"+sess.ID, c.tr("停止重连"), false).FillWidth().MinHeight(40).Clicked() {
						c.StopAutoReconnect(sess)
					}
				}
			}

			// Primary and secondary actions
			if mPrimaryBtn(u, p, "m-reconnect-"+sess.ID, c.tr("立即重连"), false).FillWidth().Clicked() {
				c.ReconnectSession(sess)
			}
			ui.Row(u.Key("m-disc-actions-"+sess.ID)).FillWidth().Gap(8).Children(func() {
				if sess.ConnCfg.ID != "" {
					if mSecondaryBtn(u, p, "m-edit-conn-"+sess.ID, c.tr("编辑配置"), false).Grow(1).Clicked() {
						target := sess.ConnCfg
						for _, saved := range c.Connections {
							if saved.ID == sess.ConnCfg.ID {
								target = saved
								break
							}
						}
						c.OpenEditHostForm(target)
						c.SwitchTab(TabHosts)
					}
				}
				if mDangerBtn(u, p, "m-close-sess-"+sess.ID, c.tr("关闭会话"), false).Grow(1).Clicked() {
					c.CloseSession(sess.ID)
				}
			})
		})
	})
}
