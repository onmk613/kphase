package lock

import "errors"

// ErrBusy 表示另一个 kphase 进程持有同一把锁。
var ErrBusy = errors.New("another kphase operation is already running on this data directory")
