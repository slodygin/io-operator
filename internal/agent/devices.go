/*
Copyright 2026 TODO(lodygin): assign copyright.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultSysBlockRoot is where the kernel exposes block devices.
const DefaultSysBlockRoot = "/sys/block"

// DeviceResolver enumerates the block devices a throttle should apply to.
//
// Resolving the single device that backs a volume is not possible in general:
// a PersistentVolumeClaim carries no device information, and a local-path
// volume is just a directory on some filesystem. The honest approximation is
// to throttle every real block device on the node, which bounds the pod's
// aggregate disk I/O. That is what the caller asked for, and it errs towards
// capping more rather than silently capping nothing.
type DeviceResolver struct {
	// Root is the sysfs block device directory.
	Root string
}

// NewDeviceResolver returns a resolver for the node's real block devices.
func NewDeviceResolver() *DeviceResolver {
	return &DeviceResolver{Root: DefaultSysBlockRoot}
}

// BlockDevice is a physical block device, identified the way the kernel wants it
// in io.max: by major and minor number.
type BlockDevice struct {
	// Name is the kernel name, for example "nvme0n1".
	Name string
	// DevNo is the "major:minor" string, for example "259:3".
	DevNo string
}

// DeviceNames returns the major:minor identifiers of every throttlable block
// device, sorted so the result is stable across calls and reconciles.
//
// Loop devices are excluded because they are backed by files in the page cache
// rather than by a disk: throttling them does nothing and including them
// produces confusing entries in io.max.
func (r *DeviceResolver) DeviceNames() ([]string, error) {
	entries, err := os.ReadDir(r.Root)
	if err != nil {
		return nil, fmt.Errorf("read block devices from %s: %w", r.Root, err)
	}

	devices := make([]BlockDevice, 0, len(entries))

	// Kept so a node with nothing throttlable can be diagnosed from the logs
	// rather than guessed at.
	var seen []string

	for _, entry := range entries {
		name := entry.Name()
		seen = append(seen, name)

		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") {
			continue
		}

		// Note the absence of an entry.IsDir() check here. sysfs reports
		// DT_UNKNOWN in the dirent type, and os.ReadDir trusts that type
		// instead of stat-ing, so IsDir() is false for every device
		// directory on a sysfs mount. Testing for the dev file instead is both
		// correct and cheaper, and it naturally skips the non-device entries
		// that sysfs exposes alongside the block devices.
		//
		// /sys/block/<name>/dev holds the major:minor pair. Device-mapper
		// holders expose it too, which is why this is used in preference to
		// parsing lsblk, whose columns differ between util-linux versions.
		raw, err := os.ReadFile(filepath.Join(r.Root, name, "dev"))
		if err != nil {
			continue
		}

		devNo := strings.TrimSpace(string(raw))
		if !looksLikeDevNo(devNo) {
			continue
		}

		devices = append(devices, BlockDevice{Name: name, DevNo: devNo})
	}

	if len(devices) == 0 {
		return nil, fmt.Errorf("no throttlable block devices found under %s, saw %d entries: %s",
			r.Root, len(entries), strings.Join(seen, " "))
	}

	sort.Slice(devices, func(i, j int) bool { return devices[i].DevNo < devices[j].DevNo })

	names := make([]string, 0, len(devices))
	for _, device := range devices {
		names = append(names, device.DevNo)
	}

	return names, nil
}

// looksLikeDevNo reports whether s is a "major:minor" pair of digits.
func looksLikeDevNo(s string) bool {
	major, minor, found := strings.Cut(s, ":")
	if !found {
		return false
	}

	return isDigits(major) && isDigits(minor)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}

	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}

	return true
}
