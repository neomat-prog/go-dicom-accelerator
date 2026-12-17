package source

import (
	"cmp"
	"slices"
	"strings"
)

// SortSeriesList orders series by SeriesInstanceUID.
func SortSeriesList(seriesList []SeriesInfo) {
	slices.SortStableFunc(seriesList, func(a, b SeriesInfo) int {
		return cmp.Compare(a.SeriesInstanceUID, b.SeriesInstanceUID)
	})
}

// SortInstanceInfos orders instances by InstanceNumber when available, then by
// SOPInstanceUID. UIDs are compared numerically, so "1.2.9" precedes "1.2.10".
func SortInstanceInfos(instances []InstanceInfo) {
	slices.SortStableFunc(instances, func(a, b InstanceInfo) int {
		if a.HasInstanceNumber != b.HasInstanceNumber {
			if a.HasInstanceNumber {
				return -1
			}
			return 1
		}
		if a.HasInstanceNumber && a.InstanceNumber != b.InstanceNumber {
			return cmp.Compare(a.InstanceNumber, b.InstanceNumber)
		}
		return compareUIDs(a.Ref.SOPInstanceUID, b.Ref.SOPInstanceUID)
	})
}

// compareUIDs compares UIDs component by component.
func compareUIDs(a, b string) int {
	return cmp.Or(
		slices.CompareFunc(strings.Split(a, "."), strings.Split(b, "."), compareUIDComponents),
		cmp.Compare(a, b),
	)
}

// compareUIDComponents orders numeric components by value, before any
// non-numeric ones. Components can exceed 64 bits, so they are compared as
// digit strings: without leading zeros, the longer number is the larger.
func compareUIDComponents(a, b string) int {
	aNumeric, bNumeric := isDigits(a), isDigits(b)
	switch {
	case aNumeric && bNumeric:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	case aNumeric:
		return -1
	case bNumeric:
		return 1
	default:
		return cmp.Compare(a, b)
	}
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}
