package service

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Unlink only after commit. If unlink fails or the process exits between
// commit and unlink, the receipt makes replay of this file a no-op.
func commitVPNFinal(db *gorm.DB, path string, data []byte, fold func(*gorm.DB) error) error {
	receipt := model.VPNFinalReceipt{Digest: fmt.Sprintf("%x", sha256.Sum256(append([]byte(path+"\x00"), data...)))}
	err := db.Transaction(func(tx *gorm.DB) error {
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&receipt)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		return fold(tx)
	})
	if err != nil {
		return err
	}
	if err = os.Remove(path); err != nil {
		return err
	}
	return db.Delete(&receipt).Error
}

func addVPNBytes(tx *gorm.DB, user any, name string, up, down int64) error {
	if up == 0 && down == 0 {
		return nil
	}
	result := tx.Model(user).Where("LOWER(name) = ?", strings.ToLower(name)).Updates(map[string]any{
		"up": gorm.Expr("up + ?", up), "down": gorm.Expr("down + ?", down),
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("expected one VPN accounting owner")
	}
	return nil
}
