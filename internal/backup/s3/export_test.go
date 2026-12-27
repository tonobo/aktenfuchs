package s3

import "time"

// Quick shortens the pauses between attempts.
func (c *Client) Quick() { c.pause = time.Millisecond }
