package freedom24

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// sign returns the request signature: the HMAC-SHA256, in hex, of the body
// exactly as sent followed by the timestamp. A request without a body (GET)
// signs the timestamp alone.
func sign(privateKey string, body []byte, timestamp string) string {
	mac := hmac.New(sha256.New, []byte(privateKey))
	mac.Write(body)
	mac.Write([]byte(timestamp))
	return hex.EncodeToString(mac.Sum(nil))
}
