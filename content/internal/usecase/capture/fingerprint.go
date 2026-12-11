package capture

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/horizoonn/relay/content/internal/domain"
)

const currentFingerprintVersion int16 = 1

var errUnsupportedFingerprintVersion = errors.New("unsupported fingerprint version")

func commandFingerprint(source domain.Source, keep, later bool) [32]byte {
	value := source.Text
	if source.Type == domain.SourceURL {
		value = source.OriginalURL
	}
	data := make([]byte, 0, len(value)+32)
	for _, part := range [...]string{"capture/v1", string(source.Type), value} {
		data = binary.AppendUvarint(data, uint64(len(part)))
		data = append(data, part...)
	}
	if keep {
		data = append(data, 1)
	} else {
		data = append(data, 0)
	}
	if later {
		data = append(data, 1)
	} else {
		data = append(data, 0)
	}
	return sha256.Sum256(data)
}

func fingerprintForVersion(
	version int16,
	source domain.Source,
	keep, later bool,
) ([32]byte, error) {
	if version != currentFingerprintVersion {
		return [32]byte{}, fmt.Errorf("%w: %d", errUnsupportedFingerprintVersion, version)
	}
	return commandFingerprint(source, keep, later), nil
}
