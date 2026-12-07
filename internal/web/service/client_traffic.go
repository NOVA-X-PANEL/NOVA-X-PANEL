package service

import (
	"time"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
	"github.com/mhsanaei/3x-ui/v3/internal/logger"
	"github.com/mhsanaei/3x-ui/v3/internal/util/common"
	"github.com/mhsanaei/3x-ui/v3/internal/xray"

	"gorm.io/gorm"
)

func (s *ClientService) ResetTrafficByEmail(inboundSvc *InboundService, email string) (bool, error) {
	if email == "" {
		return false, common.NewError("client email is required")
	}
	rec, err := s.GetRecordByEmail(nil, email)
	if err != nil {
		return false, err
	}
	inboundIds, err := s.GetInboundIdsForRecord(rec.Id)
	if err != nil {
		return false, err
	}

	needRestart := false
	if len(inboundIds) == 0 {
		if rErr := inboundSvc.ResetClientTrafficByEmail(email); rErr != nil {
			return false, rErr
		}
	} else {
		applies := make([]inboundApply, 0, len(inboundIds))
		for _, ibId := range inboundIds {
			applies = append(applies, inboundApply{id: ibId, run: func() (bool, error) {
				return inboundSvc.ResetClientTraffic(ibId, email)
			}})
		}
		nr, applyErr := fanoutInboundApplies(applies)
		if applyErr != nil {
			return nr, applyErr
		}
		needRestart = nr
	}

	// The Xray reset above zeroes only the client_traffics row, but the
	// displayed total is the fold of Xray + module counters: a VPN-heavy
	// identity's module rows kept their bytes and the reset visibly did
	// nothing. Zero them too, resolved by the record's (subId, email)
	// pair like the fold. Best-effort — the Xray half already committed,
	// so a module failure is logged, not returned.
	if _, mErr := s.resetModuleTrafficForRecord(rec.SubID, email); mErr != nil {
		logger.Warning("Failed to reset module traffic during traffic reset:", mErr)
	}

	// Enable only once the counters are zero: a still-depleted client enabled
	// first is switched off again by the next traffic tick.
	if !rec.Enable {
		updated := rec.ToClient()
		updated.Enable = true
		nr, uErr := s.Update(inboundSvc, rec.Id, *updated, rec.LimitHwid)
		if uErr != nil {
			logger.Warning("Failed to auto-enable client during traffic reset:", uErr)
		}
		if nr {
			needRestart = true
		}
	}
	return needRestart, nil
}

func (s *ClientService) BulkResetTraffic(inboundSvc *InboundService, emails []string) (int, error) {
	if len(emails) == 0 {
		return 0, nil
	}
	cleanEmails := trimmedUniqueEmails(emails)
	if len(cleanEmails) == 0 {
		return 0, nil
	}

	recordsByEmail, err := clientRecordsByEmail(nil, cleanEmails)
	if err != nil {
		return 0, err
	}
	affected := 0
	var resetNodes []int
	err = submitTrafficWrite(func() error {
		db := database.GetDB()
		return db.Transaction(func(tx *gorm.DB) error {
			if err := adjustGroupBaselinesForRemovedTraffic(tx, cleanEmails); err != nil {
				return err
			}
			for _, batch := range chunkStrings(cleanEmails, sqlInChunk) {
				res := tx.Model(xray.ClientTraffic{}).
					Where("email IN ?", batch).
					Updates(map[string]any{"enable": true, "up": 0, "down": 0})
				if res.Error != nil {
					return res.Error
				}
				affected += int(res.RowsAffected)
			}
			if err := clearGlobalTraffic(tx, cleanEmails...); err != nil {
				return err
			}
			for _, batch := range chunkStrings(cleanEmails, sqlInChunk) {
				if err := tx.Where("email IN ?", batch).Delete(&model.NodeClientTraffic{}).Error; err != nil {
					return err
				}
			}
			var qErr error
			resetNodes, qErr = queueNodeResets(tx, cleanEmails)
			return qErr
		})
	})
	if err != nil {
		return 0, err
	}
	inboundSvc.resetMtprotoClientQuotas(cleanEmails)
	inboundSvc.deliverNodeResetsNow(resetNodes)
	// Like ResetTrafficByEmail: the bulk Xray zeroing above leaves the
	// module rows untouched, so a VPN-heavy identity's displayed total
	// would not move. Zero each record's module rows too (best-effort,
	// like the single reset — the Xray half already committed).
	for _, e := range cleanEmails {
		rec := recordsByEmail[e]
		if rec == nil {
			continue
		}
		if _, mErr := s.resetModuleTrafficForRecord(rec.SubID, e); mErr != nil {
			logger.Warning("Failed to reset module traffic during bulk traffic reset:", mErr)
		}
	}
	// After the zeroing, as in ResetTrafficByEmail: enabling a still-depleted
	// client first lets the next traffic tick switch it off again.
	for _, e := range cleanEmails {
		rec := recordsByEmail[e]
		if rec == nil || rec.Enable {
			continue
		}
		updated := rec.ToClient()
		updated.Enable = true
		if _, uErr := s.Update(inboundSvc, rec.Id, *updated, rec.LimitHwid); uErr != nil {
			logger.Warning("Failed to auto-enable client during bulk traffic reset:", uErr)
		}
	}
	return affected, nil
}

func (s *ClientService) ResetAllClientTraffics(inboundSvc *InboundService, id int) error {
	var resetNodes []int
	var resetEmails []string
	err := submitTrafficWrite(func() error {
		var inner error
		resetEmails, resetNodes, inner = s.resetAllClientTrafficsLocked(id)
		return inner
	})
	if err == nil {
		inboundSvc.resetMtprotoClientQuotas(resetEmails)
		inboundSvc.deliverNodeResetsNow(resetNodes)
	}
	return err
}

func (s *ClientService) resetAllClientTrafficsLocked(id int) ([]string, []int, error) {
	db := database.GetDB()
	now := time.Now().Unix() * 1000
	var resetNodes []int
	var reset []string

	if err := db.Transaction(func(tx *gorm.DB) error {
		// client_traffics.inbound_id is stale: it reflects the inbound the row was
		// first inserted under and is never refreshed. Use the client_inbounds join
		// as the authoritative source for which emails belong to a given inbound.
		var resetEmails []string
		if id == -1 {
			if err := tx.Model(xray.ClientTraffic{}).Pluck("email", &resetEmails).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Table("client_inbounds ci").
				Select("c.email").
				Joins("JOIN clients c ON c.id = ci.client_id").
				Where("ci.inbound_id = ?", id).
				Pluck("c.email", &resetEmails).Error; err != nil {
				return err
			}
		}
		if len(resetEmails) == 0 {
			return nil
		}
		reset = resetEmails

		if err := adjustGroupBaselinesForRemovedTraffic(tx, resetEmails); err != nil {
			return err
		}

		result := tx.Model(xray.ClientTraffic{}).
			Where("email IN ?", resetEmails).
			Updates(map[string]any{"enable": true, "up": 0, "down": 0})

		if result.Error != nil {
			return result.Error
		}

		if err := clearGlobalTraffic(tx, resetEmails...); err != nil {
			return err
		}

		for _, batch := range chunkStrings(resetEmails, sqlInChunk) {
			if err := tx.Where("email IN ?", batch).Delete(&model.NodeClientTraffic{}).Error; err != nil {
				return err
			}
		}
		var qErr error
		if resetNodes, qErr = queueNodeResets(tx, resetEmails); qErr != nil {
			return qErr
		}

		inboundWhereText := "id "
		if id == -1 {
			inboundWhereText += " > ?"
		} else {
			inboundWhereText += " = ?"
		}

		result = tx.Model(model.Inbound{}).
			Where(inboundWhereText, id).
			Update("last_traffic_reset_time", now)

		return result.Error
	}); err != nil {
		return nil, nil, err
	}
	// Same gap as the single/bulk resets, at inbound scope: the Xray rows
	// above are zeroed, but a VPN-heavy identity's module rows would keep
	// their bytes and the displayed total would not move. The all-inbounds
	// case zeroes every module row (including module-only identities with
	// no Xray row); a single inbound resets its own clients' rows.
	if id == -1 {
		if mErr := NewUnifiedClientService().ResetAllModuleIdentityTraffic(); mErr != nil {
			logger.Warning("Failed to reset module traffic during reset-all:", mErr)
		}
	} else if len(reset) > 0 {
		recordsByEmail, rErr := clientRecordsByEmail(nil, reset)
		if rErr == nil {
			for _, email := range reset {
				subId := ""
				if rec := recordsByEmail[email]; rec != nil {
					subId = rec.SubID
				}
				if _, mErr := s.resetModuleTrafficForRecord(subId, email); mErr != nil {
					logger.Warning("Failed to reset module traffic during reset-all:", mErr)
				}
			}
		}
	}
	return reset, resetNodes, nil
}

func (s *ClientService) ResetAllTraffics() (bool, error) {
	var affected int64
	var resetNodes []int
	err := submitTrafficWrite(func() error {
		return database.GetDB().Transaction(func(tx *gorm.DB) error {
			res := tx.Model(&xray.ClientTraffic{}).
				Where("1 = 1").
				Updates(map[string]any{"enable": true, "up": 0, "down": 0})
			if res.Error != nil {
				return res.Error
			}
			affected = res.RowsAffected
			if err := tx.Where("1 = 1").Delete(&model.ClientGlobalTraffic{}).Error; err != nil {
				return err
			}
			if err := tx.Where("1 = 1").Delete(&model.NodeClientTraffic{}).Error; err != nil {
				return err
			}
			var qErr error
			resetNodes, qErr = queueNodeResets(tx, nil)
			return qErr
		})
	})
	if err != nil {
		return false, err
	}
	// Same gap as the single/bulk resets, at global scope: the Xray rows
	// above are zeroed, but a VPN-heavy identity's module rows would keep
	// their bytes and the displayed total would not move.
	if mErr := NewUnifiedClientService().ResetAllModuleIdentityTraffic(); mErr != nil {
		logger.Warning("Failed to reset module traffic during reset-all:", mErr)
	}
	inbounds := &InboundService{}
	inbounds.resetAllMtprotoQuotas()
	inbounds.deliverNodeResetsNow(resetNodes)
	return affected > 0, nil
}
