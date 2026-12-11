package postgres

import (
	"bytes"

	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/resultproto"
)

const MaxResultPayloadBytes = 512 << 10

func EncodeResult(r domain.Result) ([]byte, [32]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, [32]byte{}, err
	}
	wire := resultproto.ToProto(r)
	if proto.Size(wire) > MaxResultPayloadBytes {
		return nil, [32]byte{}, domain.ErrInvalidResult
	}
	hash, err := contract.ResultDigest(wire)
	if err != nil {
		return nil, [32]byte{}, domain.ErrInvalidResult
	}
	payload, err := proto.MarshalOptions{Deterministic: true}.Marshal(wire)
	return payload, hash, err
}

func DecodeResult(payload, hash []byte) (domain.Result, error) {
	if len(payload) == 0 || len(payload) > MaxResultPayloadBytes || len(hash) != 32 {
		return domain.Result{}, domain.ErrCorruptResult
	}
	var wire pb.ProcessingResult
	if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(payload, &wire); err != nil {
		return domain.Result{}, domain.ErrCorruptResult
	}
	actual, err := contract.ResultDigest(&wire)
	if err != nil || !bytes.Equal(actual[:], hash) {
		return domain.Result{}, domain.ErrCorruptResult
	}
	result, err := resultproto.FromProto(&wire)
	if err != nil {
		return domain.Result{}, domain.ErrCorruptResult
	}
	return result, nil
}
