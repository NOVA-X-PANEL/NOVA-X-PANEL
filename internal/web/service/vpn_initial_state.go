package service

import (
	"fmt"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"gorm.io/gorm"
)

// createLinkedVPNUser keeps a new VPN identity in sync with its parent
// client before any worker can publish credentials. A standalone module
// user has no parent and retains its normal initial state.
func createLinkedVPNUser(db *gorm.DB, user any, subID string) error {
	if subID == "" {
		return db.Create(user).Error
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var disabled int64
		if err := tx.Model(&model.ClientRecord{}).
			Where("sub_id = ? AND enable = ?", subID, false).
			Count(&disabled).Error; err != nil {
			return fmt.Errorf("read linked client state: %w", err)
		}
		if err := tx.Create(user).Error; err != nil {
			return err
		}
		if disabled == 0 {
			return nil
		}
		// The module models have default:true. GORM replaces false on
		// insert, so set it explicitly on the new primary key before commit.
		result := tx.Model(user).UpdateColumn("enable", false)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return fmt.Errorf("expected one new VPN user, updated %d", result.RowsAffected)
		}
		return nil
	})
}
