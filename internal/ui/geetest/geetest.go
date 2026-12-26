package geetest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	mewosync "mewossh/internal/sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	titlePrefix  = "__MEWO_GT4__:"
	callbackPath = "/__mewo_captcha__"
)

// ErrWebViewUnavailable indicates the current binary or runtime cannot host an embedded WebView.
var ErrWebViewUnavailable = errors.New("geetest: embedded webview unavailable")

// Outcome describes how an in-app Geetest verification session ended.
type Outcome int

const (
	OutcomeSuccess Outcome = iota
	OutcomeCanceled
	OutcomeError
)

// Result is returned once when the in-app Geetest widget succeeds, closes, or errors.
type Result struct {
	Outcome Outcome
	Payload *mewosync.CaptchaPayload
	Message string
}

// Options configures the embedded Geetest v4 WebView page.
type Options struct {
	CaptchaID   string
	OriginURL   string
	Dark        bool
	Background  string
	TextColor   string
	MutedColor  string
	AccentColor string
	Language    string // "zho" or "eng"
}

// Session owns one sandboxed mygo.WebView hosting Geetest v4.
type Session struct {
	WebView *mygo.WebView
	once    sync.Once
	closed  atomic.Bool
	offs    []func()
}

// ColorHex formats a ui.Color into a CSS #RRGGBB hex string.
func ColorHex(c ui.Color) string {
	return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
}

func validCaptchaID(id string) bool {
	if len(id) < 4 || len(id) > 128 {
		return false
	}
	for i := 0; i < len(id); i++ {
		ch := id[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func normalizeOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "https://ssh.mewoo.us"
	}
	return u.Scheme + "://" + u.Host
}

type pageConfig struct {
	CaptchaID   string `json:"captchaId"`
	Language    string `json:"language"`
	CallbackURL string `json:"callbackURL"`
	TitlePrefix string `json:"titlePrefix"`
	LoadingText string `json:"loadingText"`
	PromptText  string `json:"promptText"`
	LoadErrText string `json:"loadErrText"`
	FailErrText string `json:"failErrText"`
}

// BuildHTML builds a self-contained, zero-chrome HTML page that loads Geetest v4
// with product:"bind" and automatically opens the verification popup.
func BuildHTML(opts Options) (html string, baseURL string, err error) {
	id := strings.TrimSpace(opts.CaptchaID)
	if !validCaptchaID(id) {
		return "", "", errors.New("geetest: invalid captcha_id")
	}
	origin := normalizeOrigin(opts.OriginURL)
	baseURL = origin + "/"

	lang := strings.TrimSpace(opts.Language)
	if lang == "" {
		lang = "zho"
	}
	bg := strings.TrimSpace(opts.Background)
	if bg == "" {
		if opts.Dark {
			bg = "#16181D"
		} else {
			bg = "#FFFFFF"
		}
	}
	fg := strings.TrimSpace(opts.TextColor)
	if fg == "" {
		if opts.Dark {
			fg = "#F2F4F8"
		} else {
			fg = "#181A1F"
		}
	}
	muted := strings.TrimSpace(opts.MutedColor)
	if muted == "" {
		if opts.Dark {
			muted = "#8E95A2"
		} else {
			muted = "#667085"
		}
	}
	accent := strings.TrimSpace(opts.AccentColor)
	if accent == "" {
		accent = "#12B886"
	}
	colorScheme := "light"
	if opts.Dark {
		colorScheme = "dark"
	}

	cfg := pageConfig{
		CaptchaID:   id,
		Language:    lang,
		CallbackURL: origin + callbackPath,
		TitlePrefix: titlePrefix,
		LoadingText: "正在加载安全验证…",
		PromptText:  "请完成安全验证",
		LoadErrText: "安全验证加载失败，请检查网络后重试",
		FailErrText: "安全验证失败，请重试",
	}
	if strings.HasPrefix(strings.ToLower(lang), "en") {
		cfg.LoadingText = "Loading verification…"
		cfg.PromptText = "Complete the security check"
		cfg.LoadErrText = "Failed to load verification. Check your network and try again."
		cfg.FailErrText = "Security check failed. Try again."
	}

	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return "", "", err
	}
	safeJSON := strings.ReplaceAll(string(cfgJSON), "<", `\u003c`)
	safeJSON = strings.ReplaceAll(safeJSON, ">", `\u003e`)
	safeJSON = strings.ReplaceAll(safeJSON, "&", `\u0026`)

	const tmpl = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, maximum-scale=1, user-scalable=no">
<meta name="referrer" content="no-referrer">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline' https:; style-src 'unsafe-inline' https:; img-src data: blob: https:; font-src data: https:; connect-src https:; frame-src https:; base-uri 'none'; form-action 'none';">
<title>MewoSSH Verification</title>
<style>
:root { color-scheme: %s; }
* { box-sizing: border-box; -webkit-tap-highlight-color: transparent; }
html, body {
  width: 100%%;
  height: 100%%;
  margin: 0;
  padding: 0;
  overflow: hidden;
  background: %s;
  color: %s;
  font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "HarmonyOS Sans SC", "PingFang SC", "Microsoft YaHei", sans-serif;
}
.stage {
  width: 100%%;
  height: 100%%;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  padding: 20px;
  text-align: center;
}
.spinner {
  width: 24px;
  height: 24px;
  border-radius: 50%%;
  border: 2.5px solid rgba(128, 128, 128, 0.25);
  border-top-color: %s;
  animation: spin 0.8s linear infinite;
}
.status {
  font-size: 13px;
  color: %s;
  line-height: 1.4;
}
.geetest_mask {
  background: transparent !important;
}
@keyframes spin {
  to { transform: rotate(360deg); }
}
</style>
</head>
<body>
<div class="stage" id="stage">
  <div class="spinner" id="spinner"></div>
  <div class="status" id="status"></div>
</div>
<script>
(function() {
  var cfg = %s;
  var statusEl = document.getElementById("status");
  var spinnerEl = document.getElementById("spinner");
  statusEl.textContent = cfg.loadingText;

  var settled = false;
  var captchaObj = null;
  var timer = null;

  function emit(payload) {
    if (settled) return;
    settled = true;
    if (timer) { clearTimeout(timer); timer = null; }
    try {
      document.title = cfg.titlePrefix + encodeURIComponent(JSON.stringify(payload));
    } catch (_) {}
    try {
      var qs = new URLSearchParams();
      Object.keys(payload).forEach(function(k) {
        if (payload[k] !== undefined && payload[k] !== null) {
          qs.set(k, String(payload[k]));
        }
      });
      window.location.href = cfg.callbackURL + "?" + qs.toString();
    } catch (_) {}
  }

  function fail(msg) {
    spinnerEl.style.display = "none";
    statusEl.textContent = msg || cfg.loadErrText;
    emit({ status: "error", message: msg || cfg.loadErrText });
  }

  timer = setTimeout(function() {
    fail(cfg.loadErrText);
  }, 15000);

  function startGeetest() {
    if (settled) return;
    if (typeof window.initGeetest4 !== "function") {
      fail(cfg.loadErrText);
      return;
    }
    try {
      window.initGeetest4({
        captchaId: cfg.captchaId,
        product: "bind",
        language: cfg.language
      }, function(captcha) {
        if (settled) {
          try { captcha.destroy(); } catch (_) {}
          return;
        }
        captchaObj = captcha;
        captcha.onReady(function() {
          if (settled) return;
          if (timer) { clearTimeout(timer); timer = null; }
          spinnerEl.style.display = "none";
          statusEl.textContent = cfg.promptText;
          try {
            captcha.showCaptcha();
          } catch (_) {
            fail(cfg.loadErrText);
          }
        });
        captcha.onSuccess(function() {
          if (settled) return;
          var v = captcha.getValidate();
          if (!v || !v.lot_number || !v.captcha_output || !v.pass_token || !v.gen_time) {
            fail(cfg.failErrText);
            return;
          }
          emit({
            status: "ok",
            lot_number: String(v.lot_number),
            captcha_output: String(v.captcha_output),
            pass_token: String(v.pass_token),
            gen_time: String(v.gen_time)
          });
        });
        captcha.onClose(function() {
          emit({ status: "close" });
        });
        captcha.onError(function() {
          fail(cfg.failErrText);
        });
      });
    } catch (_) {
      fail(cfg.loadErrText);
    }
  }

  var s = document.createElement("script");
  s.src = "https://static.geetest.com/v4/gt4.js";
  s.async = true;
  s.referrerPolicy = "no-referrer";
  s.onload = startGeetest;
  s.onerror = function() { fail(cfg.loadErrText); };
  document.head.appendChild(s);

  window.addEventListener("beforeunload", function() {
    try { if (captchaObj) captchaObj.destroy(); } catch (_) {}
  });
})();
</script>
</body>
</html>`

	html = fmt.Sprintf(tmpl, colorScheme, bg, fg, accent, muted, safeJSON)
	return html, baseURL, nil
}

type rawPayload struct {
	Status        string `json:"status"`
	Message       string `json:"message"`
	LotNumber     string `json:"lot_number"`
	CaptchaOutput string `json:"captcha_output"`
	PassToken     string `json:"pass_token"`
	GenTime       string `json:"gen_time"`
}

func decodeRawResult(raw rawPayload) (Result, bool) {
	switch raw.Status {
	case "ok":
		if raw.LotNumber == "" || raw.CaptchaOutput == "" || raw.PassToken == "" || raw.GenTime == "" {
			return Result{Outcome: OutcomeError, Message: "安全验证参数不完整，请重试"}, true
		}
		return Result{
			Outcome: OutcomeSuccess,
			Payload: &mewosync.CaptchaPayload{
				LotNumber:     raw.LotNumber,
				CaptchaOutput: raw.CaptchaOutput,
				PassToken:     raw.PassToken,
				GenTime:       raw.GenTime,
			},
		}, true
	case "close":
		return Result{Outcome: OutcomeCanceled}, true
	case "error":
		msg := strings.TrimSpace(raw.Message)
		if msg == "" {
			msg = "安全验证失败，请重试"
		}
		return Result{Outcome: OutcomeError, Message: msg}, true
	default:
		return Result{}, false
	}
}

// ParseTitleResult extracts a Geetest Result encoded in document.title.
func ParseTitleResult(title string) (Result, bool) {
	if !strings.HasPrefix(title, titlePrefix) {
		return Result{}, false
	}
	encoded := strings.TrimPrefix(title, titlePrefix)
	decoded, err := url.QueryUnescape(encoded)
	if err != nil {
		return Result{}, false
	}
	var raw rawPayload
	if err := json.Unmarshal([]byte(decoded), &raw); err != nil {
		return Result{}, false
	}
	return decodeRawResult(raw)
}

// ParseCallbackURL extracts a Geetest Result encoded in the intercepted callback navigation URL.
func ParseCallbackURL(rawURL string) (Result, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Path != callbackPath {
		return Result{}, false
	}
	q := u.Query()
	return decodeRawResult(rawPayload{
		Status:        q.Get("status"),
		Message:       q.Get("message"),
		LotNumber:     q.Get("lot_number"),
		CaptchaOutput: q.Get("captcha_output"),
		PassToken:     q.Get("pass_token"),
		GenTime:       q.Get("gen_time"),
	})
}

// Available reports whether win can currently host an embedded WebView.
func Available(win *mygo.Window) bool {
	return win != nil && !win.IsDestroyed() && mygo.WebViewAvailable()
}

// Open creates an untrusted embedded WebView on win and starts in-app Geetest v4 verification.
// onResult is invoked at most once when verification finishes, closes, or errors.
func Open(win *mygo.Window, opts Options, onResult func(Result)) (*Session, error) {
	if !Available(win) {
		return nil, ErrWebViewUnavailable
	}
	html, baseURL, err := BuildHTML(opts)
	if err != nil {
		return nil, err
	}
	bg := strings.TrimSpace(opts.Background)
	if bg == "" {
		if opts.Dark {
			bg = "#16181D"
		} else {
			bg = "#FFFFFF"
		}
	}
	wv, err := win.NewWebView(mygo.WebViewOptions{
		BackgroundColor: bg,
		Page: mygo.PageOptions{
			Untrusted: true,
		},
	})
	if err != nil {
		return nil, err
	}

	sess := &Session{WebView: wv}
	deliver := func(res Result) {
		if sess.closed.Load() {
			return
		}
		sess.once.Do(func() {
			if onResult != nil {
				onResult(res)
			}
		})
	}

	pg := wv.Page()
	sess.offs = append(sess.offs,
		pg.OnPageTitleUpdated(func(e *mygo.TitleEvent) {
			if e == nil {
				return
			}
			if res, ok := ParseTitleResult(e.Title); ok {
				deliver(res)
			}
		}),
		pg.OnWillNavigate(func(e *mygo.NavigateEvent) {
			if e == nil {
				return
			}
			// Allow initial LoadHTML base document if a backend notifies for it; block all other navigations.
			if e.URL == baseURL {
				return
			}
			e.PreventDefault()
			if res, ok := ParseCallbackURL(e.URL); ok {
				deliver(res)
			}
		}),
		pg.OnDidFailLoad(func(_ *mygo.LoadError) {
			deliver(Result{Outcome: OutcomeError, Message: "安全验证加载失败，请检查网络后重试"})
		}),
		pg.OnRenderProcessGone(func(_ string) {
			deliver(Result{Outcome: OutcomeError, Message: "安全验证组件异常中断，请重试"})
		}),
	)

	pg.LoadHTML(html, baseURL)
	return sess, nil
}

// Close detaches all page listeners and destroys the embedded WebView.
func (s *Session) Close() {
	if s == nil {
		return
	}
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	for _, off := range s.offs {
		if off != nil {
			off()
		}
	}
	s.offs = nil
	if s.WebView != nil && !s.WebView.IsDestroyed() {
		s.WebView.Destroy()
	}
}
