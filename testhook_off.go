//go:build !fastloader_testhook

package fastloader

import "time"

func hookAt(hookSite) {}

func hookHash[K comparable](K) (uint64, bool) { return 0, false }

func hookSpareSpinLimit(def int) int { return def }

func hookArmTimer(wait time.Duration, _ any, fire func()) { time.AfterFunc(wait, fire) }

func hookExecute(hookSite, any) {}
