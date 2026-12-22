// Package model holds the constants, types and errors shared by all layers.
package model

import (
	"errors"
	"time"
)

const (
	SetUsers = "users"
	SetItems = "items"

	BinPrefs = "prefs"
	BinViews = "views"
	BinTags  = "tags"

	MaxViews   = 20
	MaxViewAge = 7 * 24 * time.Hour

	// ReservedIDBase is the start of the ID range used by check, demo, spike and
	// integration tests. Loaded data must stay far below it.
	ReservedIDBase int64 = 1 << 62
)

var (
	ErrUserNotFound = errors.New("user not found")
	ErrUserExists   = errors.New("user already exists")
)

// Prefs is the user preference document, owned by a separate service.
type Prefs map[string]any

// View is one viewed item. Tags is filled by the service layer only.
type View struct {
	ItemID int64
	TS     time.Time
	Tags   []string
}

// UserRecord is what the store returns: prefs plus filtered, sorted (newest first) views.
type UserRecord struct {
	Prefs Prefs
	Views []View
}

// Profile is the merged read-path result.
type Profile struct {
	UserID int64
	Prefs  Prefs
	Views  []View
}
