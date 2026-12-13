package apptime

import (
	"sync/atomic"
	"time"

	_ "time/tzdata"
)

var current atomic.Pointer[time.Location]

func Set(name string) error {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return err
	}
	current.Store(loc)
	return nil
}

func Valid(name string) bool {
	_, err := time.LoadLocation(name)
	return err == nil
}

func Location() *time.Location {
	if loc := current.Load(); loc != nil {
		return loc
	}
	return time.Local
}

func Now() time.Time {
	return time.Now().In(Location())
}
