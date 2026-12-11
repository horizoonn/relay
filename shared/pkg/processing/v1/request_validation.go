package processingv1

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"uuid"

	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"
)

const (
	maxStatesBatchSize  = 100
	maxExtractorVersion = 128
	maxPlainTextBytes   = 256 * 1024
	maxTitleRunes       = 512
	maxDescriptionBytes = 8 * 1024
	maxAuthorRunes      = 256
	maxSiteNameRunes    = 256
	maxMetadataURLBytes = 4096
	canonicalUUIDLength = 36
	processingSchemaV1  = 1
)

var ErrInvalidMessage = errors.New("invalid Processing contract message")

func validUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && len(value) == canonicalUUIDLength && id != uuid.Nil()
}

func ValidateTarget(target *pb.ProcessingTarget) error {
	if !validUUID(target.GetItemId()) || !validUUID(target.GetRunId()) || target.GetGeneration() <= 0 {
		return ErrInvalidMessage
	}
	return nil
}

func ValidateAttempt(attempt *pb.ProcessingAttempt) error {
	if err := ValidateTarget(attempt.GetTarget()); err != nil {
		return err
	}
	phase := attempt.GetPhase()
	validPhase := phase == pb.ProcessingPhase_PROCESSING_PHASE_EXTRACT ||
		phase == pb.ProcessingPhase_PROCESSING_PHASE_DELIVER
	if attempt.GetAttemptNo() <= 0 || !validUUID(attempt.GetAttemptToken()) || !validPhase {
		return ErrInvalidMessage
	}
	return nil
}

func ValidateBeginRequest(request *pb.BeginProcessingRequest) error {
	return ValidateAttempt(request.GetAttempt())
}

func ValidateStatesRequest(request *pb.GetProcessingStatesRequest) error {
	targets := request.GetTargets()
	if len(targets) == 0 || len(targets) > maxStatesBatchSize {
		return ErrInvalidMessage
	}
	for _, target := range targets {
		if err := ValidateTarget(target); err != nil {
			return err
		}
	}
	return nil
}

func ValidateApplyRequest(request *pb.ApplyProcessingResultRequest) error {
	if err := ValidateAttempt(request.GetAttempt()); err != nil {
		return err
	}
	if request.GetAttempt().GetPhase() != pb.ProcessingPhase_PROCESSING_PHASE_DELIVER ||
		!validUUID(request.GetResultId()) ||
		len(request.GetPayloadHash()) != sha256.Size {
		return ErrInvalidMessage
	}
	digest, err := ResultDigest(request.GetResult())
	if err != nil {
		return err
	}
	if !bytes.Equal(digest[:], request.GetPayloadHash()) {
		return ErrInvalidMessage
	}
	return nil
}
