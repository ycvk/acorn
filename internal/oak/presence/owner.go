package presence

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ycvk/acorn/internal/oak/domain"
)

// MaxOwnerNameRunes bounds the owner's name, which enters every run's
// instruction and every extraction.
const MaxOwnerNameRunes = 40

// SaveOwnerName saves the trimmed name as what Acorn calls the owner; an
// empty name leaves the owner unnamed.
func SaveOwnerName(ctx context.Context, store domain.OwnerStore, name string, at time.Time) (domain.OwnerName, error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n > MaxOwnerNameRunes {
		return domain.OwnerName{}, fmt.Errorf("%w: the name is %d characters, over the %d character limit", domain.ErrOwnerNameInvalid, n, MaxOwnerNameRunes)
	}
	if strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return domain.OwnerName{}, fmt.Errorf("%w: the name holds a line break or another control character", domain.ErrOwnerNameInvalid)
	}
	return store.SetOwnerName(ctx, name, at)
}
