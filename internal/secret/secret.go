package secret

import "errors"

// ErrUnavailable is returned when the platform cannot provide credential
// sealing (non-Windows builds).
var ErrUnavailable = errors.New("凭据加密在此平台不可用")
