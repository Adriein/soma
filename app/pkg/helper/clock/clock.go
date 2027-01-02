// Package clock
package clock

import (
	"fmt"
	"time"
	_ "time/tzdata"

	"github.com/rotisserie/eris"
)

var (
	cachedLoc = time.Local
	nowFn     = time.Now
)

func SetTimeZone(zone string) error {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return eris.Wrap(err, fmt.Sprintf("load %s location", zone))
	}

	cachedLoc = loc

	return nil
}

func Location() *time.Location {
	return cachedLoc
}

func Timestamp() int64 {
	return nowFn().In(cachedLoc).Unix()
}

func Now() time.Time {
	return nowFn().In(cachedLoc)
}

func SetNow(fn func() time.Time) {
	nowFn = fn
}

func Reset() {
	nowFn = time.Now
}
