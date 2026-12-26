package geetest

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

func TestBuildHTMLValidationAndSanitization(t *testing.T) {
	if _, _, err := BuildHTML(Options{CaptchaID: ""}); err == nil {
		t.Fatal("expected empty captcha_id to fail")
	}
	if _, _, err := BuildHTML(Options{CaptchaID: `bad"><script>`}); err == nil {
		t.Fatal("expected unsafe captcha_id to fail")
	}

	html, base, err := BuildHTML(Options{
		CaptchaID: "e6edb5c10f2fde392e5560dfaadab620",
		OriginURL: "https://ssh.mewoo.us/api/v1",
		Dark:      true,
		Language:  "zho",
	})
	if err != nil {
		t.Fatalf("BuildHTML: %v", err)
	}
	if base != "https://ssh.mewoo.us/" {
		t.Fatalf("unexpected baseURL: %q", base)
	}
	if !strings.Contains(html, "https://static.geetest.com/v4/gt4.js") {
		t.Fatal("missing gt4.js script URL")
	}
	if !strings.Contains(html, "e6edb5c10f2fde392e5560dfaadab620") {
		t.Fatal("missing captchaId in HTML")
	}
}

func TestParseTitleAndCallbackURL(t *testing.T) {
	payload, _ := json.Marshal(map[string]string{
		"status":         "ok",
		"lot_number":     "lot-1",
		"captcha_output": "out-2",
		"pass_token":     "tok-3",
		"gen_time":       "1700000000",
	})
	res, ok := ParseTitleResult(titlePrefix + url.QueryEscape(string(payload)))
	if !ok || res.Outcome != OutcomeSuccess || res.Payload == nil {
		t.Fatalf("ParseTitleResult ok=%v res=%+v", ok, res)
	}
	if res.Payload.LotNumber != "lot-1" || res.Payload.CaptchaOutput != "out-2" ||
		res.Payload.PassToken != "tok-3" || res.Payload.GenTime != "1700000000" {
		t.Fatalf("unexpected payload: %+v", res.Payload)
	}

	cbURL := "https://ssh.mewoo.us/__mewo_captcha__?" + url.Values{
		"status":         {"ok"},
		"lot_number":     {"lot-a"},
		"captcha_output": {"out-b"},
		"pass_token":     {"tok-c"},
		"gen_time":       {"1700000001"},
	}.Encode()
	res, ok = ParseCallbackURL(cbURL)
	if !ok || res.Outcome != OutcomeSuccess || res.Payload.LotNumber != "lot-a" {
		t.Fatalf("ParseCallbackURL ok=%v res=%+v", ok, res)
	}

	res, ok = ParseCallbackURL("https://ssh.mewoo.us/__mewo_captcha__?status=close")
	if !ok || res.Outcome != OutcomeCanceled {
		t.Fatalf("expected OutcomeCanceled, got ok=%v res=%+v", ok, res)
	}

	res, ok = ParseCallbackURL("https://ssh.mewoo.us/__mewo_captcha__?status=error&message=netfail")
	if !ok || res.Outcome != OutcomeError || res.Message != "netfail" {
		t.Fatalf("expected OutcomeError, got ok=%v res=%+v", ok, res)
	}

	if _, ok := ParseCallbackURL("https://ssh.mewoo.us/other?status=ok"); ok {
		t.Fatal("unrelated path should not parse as captcha result")
	}
}
