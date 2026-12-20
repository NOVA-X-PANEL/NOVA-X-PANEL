package service

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
)

const designKey = "subscriptionPageDesign"

var designColor = regexp.MustCompile("^#[0-9a-fA-F]{6}$")
var errDesign = errors.New("invalid subscription design")

// SubscriptionDesign is deliberately independent of subscription URLs and client formats.
type SubscriptionDesign struct {
	Version   int      `json:"version"`
	Order     []string `json:"order"`
	Hidden    []string `json:"hidden"`
	Primary   string   `json:"primary"`
	Secondary string   `json:"secondary"`
	Layout    string   `json:"layout"`
	Display   string   `json:"display"`
}

func validDesignKeys(keys, allowed []string) bool {
	seen := map[string]bool{}
	for _, k := range keys {
		if seen[k] || !slices.Contains(allowed, k) {
			return false
		}
		seen[k] = true
	}
	return true
}

func decodeDesign(r io.Reader) (*SubscriptionDesign, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var d SubscriptionDesign
	blocks := []string{"header", "announcement", "usage", "access", "footer"}
	if dec.Decode(&d) != nil || dec.Decode(new(any)) != io.EOF || d.Version != 1 ||
		len(d.Order) != len(blocks) || !validDesignKeys(d.Order, blocks) ||
		d.Hidden == nil || !validDesignKeys(d.Hidden, []string{"announcement", "usage", "footer", "apps", "configs"}) ||
		!designColor.MatchString(d.Primary) || !designColor.MatchString(d.Secondary) ||
		!slices.Contains([]string{"standard", "compact", "wide"}, d.Layout) ||
		!slices.Contains([]string{"tabs", "stack"}, d.Display) {
		return nil, errDesign
	}
	return &d, nil
}

func (s *SettingService) GetSubscriptionDesign() (*SubscriptionDesign, error) {
	row, err := s.getSetting(designKey)
	if database.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row.Value == "" {
		return nil, nil
	}
	return decodeDesign(strings.NewReader(row.Value))
}

func (s *SettingService) SaveSubscriptionDesign(r io.Reader) error {
	d, err := decodeDesign(r)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return s.saveSetting(designKey, string(raw))
}

func (s *SettingService) ResetSubscriptionDesign() error { return s.saveSetting(designKey, "") }
