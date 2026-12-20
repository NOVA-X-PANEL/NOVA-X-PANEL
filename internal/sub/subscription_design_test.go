package sub

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/web/service"
)

func TestSubscriptionDesign(t *testing.T) {
	seedSubDB(t)
	seedSubInbound(t, "s1", "raw", 4481, 1, `{"network":"tcp","security":"none"}`)
	seedSubProtocolInbound(t, "s1", "vm", 4482, 2, `{"network":"tcp","security":"none"}`, model.VMESS)
	old := distFS
	distFS = testDistFS
	t.Cleanup(func() { distFS = old })
	router := newSubscriptionTestRouter(subscriptionTestRouterConfig{})
	get := func(path string, html bool) string {
		req := httptest.NewRequest("GET", "http://sub.example.com"+path, nil)
		if html {
			req.Header.Set("Accept", "text/html")
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	const page = "/sub/s1"
	original := get(page, true)
	if !strings.Contains(original, "/sub/s1") || strings.Contains(original, `"design":`) {
		t.Fatal("unexpected default page")
	}
	before := map[string]string{}
	for _, p := range []string{page, "/json/s1?view=raw", "/clash/s1?view=raw", "/mihomo/s1", "/clash-legacy/s1"} {
		before[p] = get(p, false)
	}
	const valid = `{"version":1,"order":["usage","header","announcement","access","footer"],"hidden":["apps"],"primary":"#098abc","secondary":"#445566","layout":"wide","display":"stack"}`
	var s service.SettingService
	if err := s.SaveSubscriptionDesign(strings.NewReader(valid)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{valid + "{}", strings.Replace(valid, "#098abc", "<script>", 1), strings.Replace(valid, "apps", "access", 1), strings.Replace(valid, "header", "usage", 1), strings.Replace(valid, "wide", "url()", 1), strings.Replace(valid, "stack", "script", 1), strings.Replace(valid, "{", `{"html":"x",`, 1)} {
		if s.SaveSubscriptionDesign(strings.NewReader(bad)) == nil {
			t.Fatal("invalid design accepted")
		}
	}
	edited := get(page, true)
	if !strings.Contains(edited, `"design":`+valid) || !strings.Contains(edited, "/sub/s1") {
		t.Fatal("design or URL missing")
	}
	for p, want := range before {
		if get(p, false) != want {
			t.Errorf("%s changed", p)
		}
	}
	extended := strings.TrimSuffix(strings.Replace(valid, `"footer"]`, `"footer","note","guide"]`, 1), "}") + `,"meter":"bars","metrics":"left-first","phone":"single","styles":{"left":{"background":"#ff0022","size":18}},"labels":{"note":"Welcome"}}`
	if err := s.SaveSubscriptionDesign(strings.NewReader(extended)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(extended, "#ff0022", "url(foo)", 1), strings.Replace(extended, "Welcome", "<script>", 1), strings.Replace(extended, "18", "500", 1), strings.Replace(extended, "bars", "unknown", 1)} {
		if s.SaveSubscriptionDesign(strings.NewReader(bad)) == nil {
			t.Fatal("invalid extension")
		}
	}
	if !strings.Contains(get(page, true), `"meter":"bars"`) {
		t.Fatal("meter missing")
	}
	for p, want := range before {
		if get(p, false) != want {
			t.Errorf("%s changed by extended design", p)
		}
	}
	if err := s.ResetSubscriptionDesign(); err != nil {
		t.Fatal(err)
	}
	if get(page, true) != original {
		t.Error("original page not restored")
	}
}
