// Package featuregate provides a shared sentinel for features that belong to
// the MediaInfoKeeper plugin and must refuse work while its master switch is off.
package featuregate

import "errors"

// ErrDisabled is returned when an operation is owned by MediaInfoKeeper and the
// plugin master switch (mediainfo.config.enabled) is off.
var ErrDisabled = errors.New("mediainfo-keeper plugin disabled")
