package mobileapp

import (
	"context"
	"time"

	"mewossh/internal/monitor"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/vault"
)

func (c *Controller) startSessionMonitor(sess *Session, dialRes *mewossh.DialResult) {
	if sess == nil || dialRes == nil || dialRes.Client == nil {
		return
	}
	stopCh := sess.bgStopCh()
	st := &monitor.SampleState{}

	connMonitorOn := sess.ConnCfg.MonitorEnabled
	sample := func(forceSlow bool) {
		_, _, _, globalMonitorOn := c.readViewSnapshot()
		if !globalMonitorOn || !connMonitorOn {
			return
		}
		if forceSlow {
			st.RefreshSlowFields()
		}
		ctx, cancel := context.WithTimeout(c.ctx, 8*time.Second)
		defer cancel()
		snap, err := monitor.CollectOnce(ctx, dialRes.Client, st)
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.DialRes != dialRes {
				return
			}
			sess.MetricsLoading = false
			if err == nil {
				sess.Metrics = snap
				sess.MetricHistory.Add(snap, time.Now())
			}
		})
	}

	// Initial sample shortly after connection stabilizes.
	select {
	case <-stopCh:
		return
	case <-c.ctx.Done():
		return
	case <-time.After(600 * time.Millisecond):
	}
	sample(true)

	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-c.ctx.Done():
			return
		case <-sess.metricRefreshCh:
			sample(true)
		case <-ticker.C:
			// Poll continuously only when user is viewing Monitor tab or active session needs stats.
			activeID, activeTab, toolTab, _ := c.readViewSnapshot()
			if activeID == sess.ID && ((activeTab == TabTools && toolTab == ToolMonitor) || activeTab == TabTerminal) {
				sample(false)
			}
		}
	}
}

// RefreshMonitorNow requests an immediate telemetry sample for sess.
func (c *Controller) RefreshMonitorNow(sess *Session) {
	if sess == nil || sess.DialRes == nil {
		return
	}
	sess.MetricsLoading = true
	select {
	case sess.metricRefreshCh <- struct{}{}:
	default:
	}
}

// RefreshProcesses loads the remote process table for sess.
func (c *Controller) RefreshProcesses(sess *Session) {
	if sess == nil || sess.DialRes == nil || sess.DialRes.Client == nil {
		return
	}
	sess.ProcessLoading = true
	sess.ProcessError = ""
	client := sess.DialRes.Client
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		list, err := (monitor.ProcessTarget{Client: client}).List(ctx)
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.DialRes == nil || sess.DialRes.Client != client {
				return
			}
			sess.ProcessLoading = false
			if err != nil {
				sess.ProcessError = vault.SanitizeLogText(err.Error())
				return
			}
			sess.Processes = list.Items
			sess.ProcessError = ""
		})
	}()
}

// EndRemoteProcess sends SIGTERM to a confirmed remote process.
func (c *Controller) EndRemoteProcess(sess *Session, proc monitor.Process) {
	if sess == nil || sess.DialRes == nil || sess.DialRes.Client == nil {
		return
	}
	client := sess.DialRes.Client
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
		defer cancel()
		err := (monitor.ProcessTarget{Client: client}).End(ctx, proc)
		c.PostUI(func() {
			if err != nil {
				c.Notify("结束进程失败："+err.Error(), true)
				return
			}
			c.Notify("已发送终止信号到进程 "+itoa(proc.PID), false)
			c.RefreshProcesses(sess)
		})
	}()
}

// RefreshServerDetail fetches an on-demand hardware/network/port snapshot.
func (c *Controller) RefreshServerDetail(sess *Session) {
	if sess == nil || sess.DialRes == nil || sess.DialRes.Client == nil {
		return
	}
	sess.DetailLoading = true
	client := sess.DialRes.Client
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 12*time.Second)
		defer cancel()
		detail, err := monitor.CollectServerDetail(ctx, client)
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.DialRes == nil || sess.DialRes.Client != client {
				return
			}
			sess.DetailLoading = false
			if err != nil {
				c.Notify("拉取主机详情失败："+err.Error(), true)
				return
			}
			dCopy := detail
			sess.ServerDetail = &dCopy
		})
	}()
}
