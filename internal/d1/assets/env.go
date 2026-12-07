package assets

import (
	"os"
	"path/filepath"
)

// Env reads a dcide setting: DCIDE_<name>, else pwrq's PWRQ_D1_<name>, so a
// machine already set up for pwrq's copy of this model works unchanged.
func Env(name string) string {
	if v := os.Getenv("DCIDE_" + name); v != "" {
		return v
	}
	return os.Getenv("PWRQ_D1_" + name)
}

// LegacyCache is pwrq's own cache of this model (pwrq/d1 in the user cache
// directory), when it exists and is not the cache in use. dcide reads it but
// never writes it: every file there is checked against the same sha256 pins
// before use, so sharing it saves a 2 GB download without trusting pwrq.
// It is "" when the user chose a cache, since that choice is then the only
// one.
func (o *Options) LegacyCache() string {
	if o != nil && o.CacheDir != "" || Env("CACHE_DIR") != "" {
		return ""
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	legacy := filepath.Join(d, "pwrq", "d1")
	if legacy == o.Cache() {
		return ""
	}
	if st, err := os.Stat(legacy); err != nil || !st.IsDir() {
		return ""
	}
	return legacy
}

// legacy is o pointed at pwrq's cache, or nil when there is none.
func (o *Options) legacy() *Options {
	d := o.LegacyCache()
	if d == "" {
		return nil
	}
	l := *o
	l.CacheDir = d
	l.Offline = true
	return &l
}
