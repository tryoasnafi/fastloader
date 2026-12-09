//go:build fastloader_testhook

package fastloader

import (
	"sync/atomic"
	"time"
)

// hooks holds, per site, the function a goroutine runs when it reaches that site.
var hooks [siteCount]atomic.Pointer[func()]

func hookAt(site hookSite) {
	if hook := hooks[site].Load(); hook != nil {
		(*hook)()
	}
}

// hashOverride, when set, hashes every key in place of maphash, as Hash does in
// spec/tla/loader/Loader.tla.
var hashOverride atomic.Pointer[func(key any) uint64]

func hookHash[K comparable](key K) (uint64, bool) {
	if hash := hashOverride.Load(); hash != nil {
		return (*hash)(key), true
	}
	return 0, false
}

// spareSpinOverride, when set, replaces how many times a rollover that finds no spare looks again
// before it allocates.
var spareSpinOverride atomic.Pointer[int]

func hookSpareSpinLimit(def int) int {
	if n := spareSpinOverride.Load(); n != nil {
		return *n
	}
	return def
}

// timerHook, when set, receives each armed batch and its timer callback in place of
// time.AfterFunc, so a test fires each timer when its trace does.
var timerHook atomic.Pointer[func(b any, fire func())]

func hookArmTimer(wait time.Duration, b any, fire func()) {
	if hook := timerHook.Load(); hook != nil {
		(*hook)(b, fire)
		return
	}
	time.AfterFunc(wait, fire)
}

// executeHook, when set, runs at siteStart and siteFinish with the batch execute runs, so a test
// can hold each batch's execute goroutine where its trace does.
var executeHook atomic.Pointer[func(site hookSite, b any)]

func hookExecute(site hookSite, b any) {
	if hook := executeHook.Load(); hook != nil {
		(*hook)(site, b)
	}
}
