//go:build !linux

package db

// tunePlatform is a no-op away from Linux. OFD locks and fdatasync are Linux
// specific; macOS and Windows use their default durability paths.
func tunePlatform() (Tuning, error) {
	return Tuning{}, nil
}
