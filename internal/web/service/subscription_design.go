package service

import (
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
)

const designKey = "subscriptionPageDesign"

var designColor = regexp.MustCompile("^#[0-9a-fA-F]{6}$")
var errDesign = errors.New("invalid subscription design")

type designStyle struct {
	Background string `json:"background,omitempty"`
	Text       string `json:"text,omitempty"`
	Button     string `json:"button,omitempty"`
	ButtonText string `json:"buttonText,omitempty"`
	Border     string `json:"border,omitempty"`
	Radius     *int   `json:"radius,omitempty"`
	Padding    *int   `json:"padding,omitempty"`
	Size       *int   `json:"size,omitempty"`
	Weight     string `json:"weight,omitempty"`
	Align      string `json:"align,omitempty"`
	Font       string `json:"font,omitempty"`
}

func designRange(v *int, min, max int) bool       { return v == nil || (*v >= min && *v <= max) }
func designEnum(v string, allowed ...string) bool { return v == "" || slices.Contains(allowed, v) }
func (s designStyle) valid() bool {
	for _, c := range []string{s.Background, s.Text, s.Button, s.ButtonText, s.Border} {
		if c != "" && !designColor.MatchString(c) {
			return false
		}
	}
	return designRange(s.Radius, 0, 36) && designRange(s.Padding, 0, 32) && designRange(s.Size, 12, 24) && designEnum(s.Weight, "400", "500", "600", "700") && designEnum(s.Align, "start", "center", "end") && designEnum(s.Font, "inherit", "system-ui", "serif", "monospace")
}

var unsafeLabel = regexp.MustCompile(`[<>\x00-\x09\x0b-\x1f\x7f-\x9f]`)

func (d *SubscriptionDesign) validOptions() bool {
	for k, v := range d.Styles {
		if !slices.Contains([]string{"page", "header", "announcement", "usage", "access", "footer", "note", "guide", "used", "left"}, k) || !v.valid() {
			return false
		}
	}
	for k, v := range d.Labels {
		if !slices.Contains([]string{"title", "mark", "badge", "announcement", "used", "left", "links", "apps", "configs", "support", "footer", "note", "guide"}, k) || len(utf16.Encode([]rune(v))) > 320 || unsafeLabel.MatchString(v) {
			return false
		}
	}
	return designRange(d.Gap, 0, 36) && (d.Canvas == "" || designColor.MatchString(d.Canvas)) && designEnum(d.Meter, "classic", "numbers", "bars", "rings", "cards") && designEnum(d.Metrics, "used-first", "left-first", "used", "left") && designEnum(d.Phone, "auto", "single", "double") && designEnum(d.Columns, "auto", "single", "double")
}

// SubscriptionDesign is deliberately independent of subscription URLs and client formats.
type SubscriptionDesign struct {
	Version   int                    `json:"version"`
	Order     []string               `json:"order"`
	Hidden    []string               `json:"hidden"`
	Primary   string                 `json:"primary"`
	Secondary string                 `json:"secondary"`
	Layout    string                 `json:"layout"`
	Display   string                 `json:"display"`
	Styles    map[string]designStyle `json:"styles,omitempty"`
	Labels    map[string]string      `json:"labels,omitempty"`
	Meter     string                 `json:"meter,omitempty"`
	Metrics   string                 `json:"metrics,omitempty"`
	Phone     string                 `json:"phone,omitempty"`
	Columns   string                 `json:"columns,omitempty"`
	Gap       *int                   `json:"gap,omitempty"`
	Canvas    string                 `json:"canvas,omitempty"`
	HideID    bool                   `json:"hideId,omitempty"`
	HideBadge bool                   `json:"hideBadge,omitempty"`
	HideStats bool                   `json:"hideStats,omitempty"`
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
		!d.validOptions() || !validDesignKeys(d.Order, append(blocks, "note", "guide")) ||
		d.Hidden == nil || !validDesignKeys(d.Hidden, []string{"announcement", "usage", "footer", "apps", "configs", "note", "guide"}) ||
		!designColor.MatchString(d.Primary) || !designColor.MatchString(d.Secondary) ||
		!slices.Contains([]string{"standard", "compact", "wide"}, d.Layout) ||
		!slices.Contains([]string{"tabs", "stack"}, d.Display) {
		return nil, errDesign
	}
	for _, key := range blocks {
		if !slices.Contains(d.Order, key) {
			return nil, errDesign
		}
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
