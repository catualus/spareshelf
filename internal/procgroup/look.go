package procgroup

import "time"

// LookEvery is how long there is between two looks at every ssh that was started from here
// (stopped_windows.go). Tests in which servers hang up do not wait that long.
var LookEvery = 10 * time.Second
