package whatsapp

import (
	"context"
	"fmt"
	"strings"

	"go.mau.fi/whatsmeow/types"
)

type NumberClient interface {
	IsOnWhatsApp(ctx context.Context, phones []string) ([]types.IsOnWhatsAppResponse, error)
}

var phoneFormatting = strings.NewReplacer("+", "", " ", "", "-", "", "(", "", ")", "")

// CheckNumbers reports, one line per number, whether it is on WhatsApp and the JID WhatsApp
// resolved for it, which can differ from the number typed (for example a Brazilian mobile with or
// without the ninth digit).
func CheckNumbers(ctx context.Context, client NumberClient, phones []string) (string, error) {
	queries := make([]string, len(phones))
	for i, phone := range phones {
		digits := phoneFormatting.Replace(phone)
		if digits == "" || !IsDigits(digits) {
			return "", fmt.Errorf("invalid phone number %q: use digits with the country code", phone)
		}
		queries[i] = "+" + digits
	}
	resp, err := client.IsOnWhatsApp(ctx, queries)
	if err != nil {
		return "", fmt.Errorf("error checking numbers: %w", err)
	}
	byQuery := make(map[string]types.IsOnWhatsAppResponse, len(resp))
	for _, info := range resp {
		byQuery[strings.TrimPrefix(info.Query, "+")] = info
	}
	lines := make([]string, len(queries))
	for i, q := range queries {
		number := q[1:]
		info, ok := byQuery[number]
		if !ok || !info.IsIn {
			lines[i] = number + ": not on WhatsApp"
			continue
		}
		// With LID addressing the JID is the LID, and the phone number JID comes separately.
		jid := info.PhoneNumber
		if jid.IsEmpty() {
			jid = info.JID
		}
		lines[i] = fmt.Sprintf("%s: on WhatsApp as %s", number, jid)
		if v := info.VerifiedName; v != nil && v.Details.GetVerifiedName() != "" {
			lines[i] += fmt.Sprintf(", business %q (verified level: %s)", v.Details.GetVerifiedName(), v.VerifiedLevel)
		}
	}
	return strings.Join(lines, "\n"), nil
}
