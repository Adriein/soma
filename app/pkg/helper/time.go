package helper

import (
	"fmt"
	"time"

	"github.com/rotisserie/eris"
)

var cachedLoc *time.Location

func SetTimeZone(zone string) error {
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return eris.Wrap(err, fmt.Sprintf("load %s location", zone))
	}

	cachedLoc = loc

	return nil
}

func Timestamp() int64 {
	return time.Now().In(cachedLoc).Unix()
}
