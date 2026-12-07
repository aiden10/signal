package handlers

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"unicode"

	"signal/db"
)

type AllowlistHandler struct {
	database           *db.Database
	adminPhone         string
	defaultCountryCode string
}

func NewAllowlistHandler(database *db.Database, adminPhone string) *AllowlistHandler {
	defaultCountryCode := inferCountryCode(adminPhone)
	normalizedAdmin, _ := NormalizePhone(adminPhone, defaultCountryCode)
	return &AllowlistHandler{
		database:           database,
		adminPhone:         normalizedAdmin,
		defaultCountryCode: defaultCountryCode,
	}
}

func inferCountryCode(phone string) string {
	trimmed := strings.TrimSpace(phone)
	digits := extractDigits(trimmed)
	if strings.HasPrefix(trimmed, "+1") && len(digits) == 11 {
		return "1"
	}
	if len(digits) == 11 && strings.HasPrefix(digits, "1") {
		return "1"
	}
	return "1"
}

func extractDigits(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizePhone normalizes user-entered or Signal-provided phone numbers into E.164 format.
// For example, with defaultCountryCode "1":
//   - "647-555-1234" -> "+16475551234"
//   - "16475551234"  -> "+16475551234"
//   - "+16475551234" -> "+16475551234"
//   - "+447911123456" -> "+447911123456"
func NormalizePhone(raw, defaultCountryCode string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("phone number cannot be empty")
	}

	hasPlus := strings.HasPrefix(trimmed, "+")
	digits := extractDigits(trimmed)
	if len(digits) < 7 || len(digits) > 15 {
		return "", fmt.Errorf("invalid phone number %q", raw)
	}

	if hasPlus {
		return "+" + digits, nil
	}

	cc := extractDigits(defaultCountryCode)
	if cc == "" {
		cc = "1"
	}

	if len(digits) == 10 && cc == "1" {
		return "+1" + digits, nil
	}
	if len(digits) == 11 && strings.HasPrefix(digits, "1") && cc == "1" {
		return "+" + digits, nil
	}
	if !strings.HasPrefix(digits, cc) && len(digits)+len(cc) <= 15 {
		return "+" + cc + digits, nil
	}

	return "+" + digits, nil
}

func (h *AllowlistHandler) AdminPhone() string {
	return h.adminPhone
}

func (h *AllowlistHandler) IsAdmin(sender string) bool {
	if h == nil || h.adminPhone == "" {
		return false
	}
	normalized, err := NormalizePhone(sender, h.defaultCountryCode)
	if err != nil {
		return false
	}
	return normalized == h.adminPhone
}

func (h *AllowlistHandler) IsAllowed(sender string) bool {
	if h == nil {
		return false
	}
	normalized, err := NormalizePhone(sender, h.defaultCountryCode)
	if err != nil {
		return false
	}
	if h.adminPhone != "" && normalized == h.adminPhone {
		return true
	}
	if h.database == nil {
		return false
	}
	allowed, err := h.database.IsAllowedUser(normalized)
	if err != nil {
		log.Printf("failed checking allowlist for %s: %v", normalized, err)
		return false
	}
	return allowed
}

func (h *AllowlistHandler) Allow(rawPhone, addedBy string) (string, error) {
	normalized, err := NormalizePhone(rawPhone, h.defaultCountryCode)
	if err != nil {
		return "", err
	}
	if h.database != nil {
		if err := h.database.AddAllowedUser(normalized, addedBy); err != nil {
			return "", err
		}
	}
	return normalized, nil
}

func (h *AllowlistHandler) Disallow(rawPhone string) (string, bool, error) {
	normalized, err := NormalizePhone(rawPhone, h.defaultCountryCode)
	if err != nil {
		return "", false, err
	}
	if h.adminPhone != "" && normalized == h.adminPhone {
		return normalized, false, fmt.Errorf("cannot remove the admin number (%s) from the allowlist", h.adminPhone)
	}
	if h.database == nil {
		return normalized, false, nil
	}
	removed, err := h.database.RemoveAllowedUser(normalized)
	return normalized, removed, err
}

func (h *AllowlistHandler) List() ([]string, error) {
	seen := make(map[string]bool)
	var list []string

	if h.adminPhone != "" {
		seen[h.adminPhone] = true
		list = append(list, h.adminPhone)
	}

	if h.database != nil {
		dbUsers, err := h.database.ListAllowedUsers()
		if err != nil {
			return nil, err
		}
		for _, phone := range dbUsers {
			if !seen[phone] {
				seen[phone] = true
				list = append(list, phone)
			}
		}
	}

	sort.Strings(list)
	return list, nil
}
