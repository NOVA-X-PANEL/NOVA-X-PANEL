package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestBulkAdjustClientScopeAndUnlimited(t *testing.T) {
	for _, attached := range []bool{false, true} {
		for _, all := range []bool{false, true} {
			for _, skip := range []bool{false, true} {
				t.Run(fmt.Sprintf("attached=%t/all=%t/skip=%t", attached, all, skip), func(t *testing.T) {
					owner, admin, other := ownerGuidRegressionDB(t)
					db := database.GetDB()
					// View all, update only own clients. Use a real authenticated session.
					if err := db.Model(&model.AdminRole{}).Where("id = ?", admin.RoleId).Update("permissions", `{"users":{"read":{"scope":2},"update":{"scope":1}}}`).Error; err != nil {
						t.Fatal(err)
					}
					const expiry int64 = 2100000000000
					const day = 86400000
					clients := []model.ClientRecord{
						{Email: "unlimited@example.test", Enable: true, OwnerAdminId: int64(admin.Id), ExpiryTime: expiry},
						{Email: "limited@example.test", Enable: true, OwnerAdminId: int64(admin.Id), ExpiryTime: expiry, TotalGB: 1 << 30},
						{Email: "other@example.test", Enable: true, OwnerAdminId: int64(other.Id), ExpiryTime: expiry, TotalGB: 1 << 30},
					}
					if err := db.Create(&clients).Error; err != nil {
						t.Fatal(err)
					}
					// Exercise both record-only clients and clients attached to an inbound.
					if attached {
						ib := model.Inbound{UserId: owner.Id, Enable: true, Port: 48122, Tag: "bulk-adjust", Protocol: model.VLESS, Settings: `{"clients":[]}`, StreamSettings: `{"network":"tcp","security":"none"}`}
						if err := db.Create(&ib).Error; err != nil {
							t.Fatal(err)
						}
						var entries []*model.Client
						for _, client := range clients {
							entries = append(entries, client.ToClient())
							if err := db.Create(&model.ClientInbound{ClientId: client.Id, InboundId: ib.Id}).Error; err != nil {
								t.Fatal(err)
							}
						}
						settings, err := json.Marshal(map[string]any{"clients": entries})
						if err != nil {
							t.Fatal(err)
						}
						if err := db.Model(&ib).Update("settings", string(settings)).Error; err != nil {
							t.Fatal(err)
						}
					}
					router, cookies := ownerGuidRegressionLogin(t, admin)
					// Inject an out-of-scope address alongside the selection. All must resolve
					// the permission scope on the server, not trust the browser's page.
					emails := []string{clients[0].Email, clients[2].Email}
					if all {
						emails = []string{}
					}
					res := ownerGuidRegressionCall(t, router, cookies, http.MethodPost, "/clients/bulkAdjust", map[string]any{
						"emails": emails, "all": all, "skipUnlimited": skip, "addDays": 1, "addBytes": 0, "limitHwid": nil, "adTag": "", "flow": "",
					})
					var result struct {
						Success bool
						Obj     struct{ Adjusted int }
					}
					if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || !result.Success || res.Code != http.StatusOK {
						t.Fatalf("status %d response %s", res.Code, res.Body.String())
					}
					adjusted := 0
					for i, c := range clients {
						var got model.ClientRecord
						if err := db.First(&got, c.Id).Error; err != nil {
							t.Fatal(err)
						}
						want := expiry
						if (i == 0 && !skip) || (i == 1 && all) {
							want += day
							adjusted++
						}
						if got.ExpiryTime != want || got.TotalGB != c.TotalGB || got.OwnerAdminId != c.OwnerAdminId || !got.Enable {
							t.Errorf("%s expiry=%d want %d, quota=%d owner=%d enabled=%v", c.Email, got.ExpiryTime, want, got.TotalGB, got.OwnerAdminId, got.Enable)
						}
					}
					if result.Obj.Adjusted != adjusted {
						t.Errorf("want %d adjusted, got %s", adjusted, res.Body.String())
					}
				})
			}
		}
	}
}
