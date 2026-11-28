package sub

import (
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

// keepAliveForScalarExport returns the client's PersistentKeepalive for
// scalar (non-range) exports. NOVA keeps KeepAlive as a plain *int, so this
// is simply the stored seconds; upstream 3.11's KeepAliveValue range handling
// was not ported.
func keepAliveForScalarExport(client model.Client) (int, bool) {
	if client.KeepAlive == nil {
		return 0, false
	}
	value := client.KeepAliveSeconds()
	return value, value > 0
}
