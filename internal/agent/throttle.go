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
	"strconv"
	"strings"
)

// Throttle keys understood by io.max. Only the write bandwidth is capped,
// matching the behaviour the operator documents: a claim limit bounds how fast
// a consumer may push data, and capping reads would punish workloads that are
// only reading their own volume.
const (
	// WriteBandwidthKey caps bytes written per second to a device.
	WriteBandwidthKey = "wbps"

	// UnlimitedValue lifts a limit in io.max. It is a keyword rather than a
	// number: the kernel treats "max" as "no limit" and drops the device from
	// io.max once every key is unlimited.
	UnlimitedValue = "max"
)

// Throttle manages the io.max file of a single cgroup.
type Throttle struct {
	// ControlFile is the path of the cgroup's io.max file.
	ControlFile string

	// writeCommand sends one command line to the kernel. It is a field so tests
	// can observe the commands the kernel would receive, which is the only way
	// to assert the one-line-per-write rule off-node.
	writeCommand func(string) error
}

// NewThrottle returns a Throttle for the given cgroup directory.
func NewThrottle(cgroupPath string) *Throttle {
	return &Throttle{ControlFile: IOControlFile(cgroupPath)}
}

// AppliedWriteBandwidth returns the write bandwidth currently configured for
// devNo, in bytes per second. It returns UnlimitedValue when no limit is set.
//
// A device that is absent from io.max has no limit, which is reported as
// unlimited rather than as an error: that is the kernel's own representation of
// "unset", and it is also the state a freshly created cgroup is in.
func (t *Throttle) AppliedWriteBandwidth(devNo string) (int64, error) {
	contents, err := os.ReadFile(t.ControlFile)
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", t.ControlFile, err)
	}

	for line := range strings.SplitSeq(string(contents), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != devNo {
			continue
		}

		for _, field := range fields[1:] {
			key, value, found := strings.Cut(field, "=")
			if !found || key != WriteBandwidthKey {
				continue
			}

			if value == UnlimitedValue {
				return 0, nil
			}

			limit, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("parse %s=%q in %s: %w", WriteBandwidthKey, value, t.ControlFile, err)
			}

			return limit, nil
		}
	}

	return 0, nil
}

// Apply sets the write bandwidth limit, in bytes per second, on every given
// device. It reports whether anything was actually written.
//
// Devices that already carry the requested limit are left alone. io.max is not
// a regular file, and rewriting it on every reconcile would generate pointless
// churn on a node.
func (t *Throttle) Apply(devices []string, bytesPerSecond int64) (bool, error) {
	if bytesPerSecond <= 0 {
		return false, fmt.Errorf("refusing to apply a write bandwidth of %d bytes per second: "+
			"zero would block writes indefinitely and hang every workload behind the claim", bytesPerSecond)
	}

	written := false

	for _, devNo := range devices {
		current, err := t.AppliedWriteBandwidth(devNo)
		if err != nil {
			return written, err
		}

		if current == bytesPerSecond {
			continue
		}

		if err := t.send(fmt.Sprintf("%s %s=%d\n", devNo, WriteBandwidthKey, bytesPerSecond)); err != nil {
			return written, err
		}

		written = true
	}

	return written, nil
}

// Release lifts the write bandwidth limit on every given device, returning
// whether anything was written.
//
// This is what runs when the claim behind a pod goes away or stops requesting a
// limit, so a consumer is never left throttled by a limit that no longer has a
// reason to exist.
func (t *Throttle) Release(devices []string) (bool, error) {
	written := false

	for _, devNo := range devices {
		current, err := t.AppliedWriteBandwidth(devNo)
		if err != nil {
			return written, err
		}

		if current == 0 {
			continue
		}

		if err := t.send(fmt.Sprintf("%s %s=%s\n", devNo, WriteBandwidthKey, UnlimitedValue)); err != nil {
			return written, err
		}

		written = true
	}

	return written, nil
}

// send dispatches a command line through the configured writer, falling back to
// a real write to the control file.
func (t *Throttle) send(payload string) error {
	if t.writeCommand != nil {
		return t.writeCommand(payload)
	}

	return t.write(payload)
}

// write sends a single command line to the control file in one write.
//
// Two properties of io.max drive this. The kernel parses only the first line of
// a buffer, so a payload naming several devices is rejected outright with
// EINVAL and each device needs its own write. And the file has to be opened
// without O_TRUNC or O_CREATE, because sysfs control files reject both.
//
// The trailing newline is kept because the kernel expects the line to be
// terminated.
func (t *Throttle) write(payload string) error {
	file, err := os.OpenFile(t.ControlFile, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s for writing: %w", t.ControlFile, err)
	}

	defer func() { _ = file.Close() }()

	if _, err := file.WriteString(payload); err != nil {
		return fmt.Errorf("write %q to %s: %w", strings.TrimSpace(payload), t.ControlFile, err)
	}

	return nil
}
