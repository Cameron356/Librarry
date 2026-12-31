package lending

import "os"

// writeFakeEpub writes a minimal placeholder epub for fake unlockers.
func writeFakeEpub(path string, data []byte) error {
	if data == nil {
		data = []byte("PK\x03\x04fake-epub")
	}
	return os.WriteFile(path, data, 0o600)
}
