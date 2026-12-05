package service

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// TestL2TPStatusClientsCarryInboundIds is the regression test for the
// L2TP module page's entitlement picker opening empty for every client:
// L2TP status rows used the shared VPNClientInfo shape, which has no
// entitlement field (only OpenConnect wrapped it in an ext type). The
// status payload must carry each client's stored inboundIds so the edit
// form can display the current entitlement.
func TestL2TPStatusClientsCarryInboundIds(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	db := database.GetDB()

	if err := db.Create(&model.L2TPUser{Name: "qa-l2tp", InboundIds: "[3,4]"}).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := db.Create(&model.L2TPUser{Name: "qa-legacy"}).Error; err != nil {
		t.Fatalf("seed legacy user: %v", err)
	}

	status, err := NewL2TPService().GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	byName := map[string][]int{}
	for _, c := range status.Clients {
		byName[c.Name] = c.InboundIds
	}
	if got := byName["qa-l2tp"]; len(got) != 2 || got[0] != 3 || got[1] != 4 {
		t.Fatalf("qa-l2tp inboundIds = %v, want [3 4]", got)
	}
	if got, ok := byName["qa-legacy"]; !ok || got == nil || len(got) != 0 {
		t.Fatalf("qa-legacy inboundIds = %v (present %v), want empty non-nil list", got, ok)
	}

	// The wire shape must expose the field under the name the frontend
	// reads (client.inboundIds), as an array.
	data, err := json.Marshal(status.Clients)
	if err != nil {
		t.Fatalf("marshal clients: %v", err)
	}
	var rows []map[string]any
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatalf("unmarshal clients: %v", err)
	}
	for _, row := range rows {
		if row["name"] == "qa-l2tp" {
			arr, ok := row["inboundIds"].([]any)
			if !ok || len(arr) != 2 {
				t.Fatalf("wire inboundIds = %v, want a 2-element array", row["inboundIds"])
			}
		}
	}
}
