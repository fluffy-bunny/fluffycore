package gencert

import (
	"fmt"
	"math"
	"time"
)

// maxValidDays is the largest --days whose duration fits in a time.Duration (~292 years).
const maxValidDays = int(math.MaxInt64 / int64(24*time.Hour))

// validForFromDays converts --days to a validity period. 0 keeps its meaning of "use the
// default" (certgen.NewBundle applies 90 days). A negative value used to silently become
// that default, and a value above maxValidDays overflowed the multiplication into a
// negative or wrapped duration; both are now rejected.
func validForFromDays(days int) (time.Duration, error) {
	if days < 0 {
		return 0, fmt.Errorf("--days must not be negative (got %d); use 0 for the default of 90 days", days)
	}
	if days > maxValidDays {
		return 0, fmt.Errorf("--days %d is too large (maximum %d); use --forever for a long-lived development bundle", days, maxValidDays)
	}
	return time.Duration(days) * 24 * time.Hour, nil
}
