package model

// AdminUsageWatermark records how much of one owned client's cumulative
// up/down counters has already been folded into the owning admin's
// lifetime usage (users.lifetime_used_bytes). The fold runs on every
// admin-usage sync and adds only the delta above the watermark, so
// deleting the client — or resetting the client's own counters — can
// never rewind the admin's accumulated usage or free its data limit.
// Rows are kept after the client is deleted: the watermark is the last
// record of what was already counted for that client identity.
type AdminUsageWatermark struct {
	Id          int    `json:"id" gorm:"primaryKey;autoIncrement"`
	Source      string `json:"source" gorm:"uniqueIndex:idx_admin_usage_wm,priority:1"` // "openvpn" | "xray"
	Key         string `json:"key" gorm:"uniqueIndex:idx_admin_usage_wm,priority:2"`    // OpenVPN user name, or Xray client email
	AdminId     int    `json:"adminId" gorm:"column:admin_id;index;default:0"`
	CountedUp   int64  `json:"countedUp" gorm:"column:counted_up;default:0"`
	CountedDown int64  `json:"countedDown" gorm:"column:counted_down;default:0"`
	UpdatedAt   int64  `json:"updatedAt" gorm:"column:updated_at;default:0"`
}
