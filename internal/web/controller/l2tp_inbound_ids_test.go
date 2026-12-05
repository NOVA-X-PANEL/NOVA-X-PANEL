package controller

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestParseInboundIdsInputForms covers the entitlement parser behind the
// L2TP add/update client endpoints. The panel UI posts the selection as
// a JSON array string ("[3,4]") inside a form field; that value cannot
// bind into the form's json.RawMessage field, so it reaches the parser
// through the PostForm (csv) fallback and must still parse — before the
// bracket-stripping fix it produced an empty-but-supplied list, which
// silently reset the client's entitlement to the default inbound.
func TestParseInboundIdsInputForms(t *testing.T) {
	cases := []struct {
		name     string
		raw      string // json.RawMessage content; "" = unbound
		csv      string
		wantIds  []int
		wantSupp bool
	}{
		{"json array raw", "[3,4]", "", []int{3, 4}, true},
		{"json empty array raw", "[]", "", nil, true},
		{"csv plain", "", "3,4", []int{3, 4}, true},
		{"csv bracketed (UI form fallback)", "", "[3,4]", []int{3, 4}, true},
		{"csv bracketed with spaces", "", "[3, 4]", []int{3, 4}, true},
		{"csv bracketed single", "", "[3]", []int{3}, true},
		{"csv explicit empty array", "", "[]", nil, true},
		{"csv empty means not supplied", "", "", nil, false},
		{"csv single id", "", "3", []int{3}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var raw []byte
			if tc.raw != "" {
				raw = []byte(tc.raw)
			}
			ids, supplied := parseInboundIdsInput(raw, tc.csv)
			if supplied != tc.wantSupp {
				t.Fatalf("supplied = %v, want %v (ids %v)", supplied, tc.wantSupp, ids)
			}
			if len(ids) != len(tc.wantIds) {
				t.Fatalf("ids = %v, want %v", ids, tc.wantIds)
			}
			for i := range ids {
				if ids[i] != tc.wantIds[i] {
					t.Fatalf("ids = %v, want %v", ids, tc.wantIds)
				}
			}
		})
	}
}

// TestL2TPInboundIdsUIFormChain reproduces the exact request the module
// page sends (form-encoded, JSON array string in the inboundIds field)
// and runs it through the controller's own fallback chain: bind (error
// tolerated, as the handler does), then PostForm, then the parser.
func TestL2TPInboundIdsUIFormChain(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newCtx := func(body string) *gin.Context {
		req := httptest.NewRequest("POST", "/panel/api/l2tp/client/update", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = req
		return c
	}

	// A two-inbound selection, exactly as HttpUtil encodes it.
	c := newCtx("name=qa&inboundIds=%5B3%2C4%5D")
	var form l2tpUpdateForm
	_ = c.ShouldBind(&form) // the handler ignores this error by design
	csv := form.InboundIdsCsv
	if csv == "" {
		csv = c.PostForm("inboundIds")
	}
	ids, supplied := parseInboundIdsInput(form.InboundIds, csv)
	if !supplied || len(ids) != 2 || ids[0] != 3 || ids[1] != 4 {
		t.Fatalf("UI chain: ids = %v supplied = %v, want [3 4] true", ids, supplied)
	}

	// No selection sent at all: not supplied, stored entitlement kept.
	c2 := newCtx("name=qa")
	var form2 l2tpUpdateForm
	_ = c2.ShouldBind(&form2)
	csv2 := form2.InboundIdsCsv
	if csv2 == "" {
		csv2 = c2.PostForm("inboundIds")
	}
	if _, supplied2 := parseInboundIdsInput(form2.InboundIds, csv2); supplied2 {
		t.Fatal("UI chain: absent inboundIds must report supplied = false")
	}
}
