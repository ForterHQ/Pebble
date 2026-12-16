package mobile

import (
	"context"

	local "pebble/server/sync/client/sync"
	syncproto "pebble/server/sync/protocol"
)

// Database shares the sync coordinator's SQLite connection with platform SDKs.
func (c *Client) Database() *local.DB { return c.db }

func (c *Client) Mutate(entry syncproto.Entry) (int64, error) {
	return c.db.Mutate(context.Background(), entry)
}
