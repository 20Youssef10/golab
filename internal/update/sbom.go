package update

import (
	"context"
	"fmt"
	"strings"
)

// in-toto predicate types used by cosign's SBOM attestations. A release must
// carry a signed attestation with one of these predicate types; provenance or
// arbitrary attestations do not satisfy the SBOM requirement.
//
// The accepted set is EXACTLY the CycloneDX 1.5 predicate the release
// pipeline has emitted since the v0.1.7 fix, plus the legacy unversioned
// CycloneDX predicate for pre-1.5 releases (item C). The earlier family
// acceptance (any bom-* version, SPDX predicates) is gone: a future
// bom-1.6 or an SPDX attestation must fail verification until the
// pipeline and this allowlist are updated together, deliberately. A
// predicate-type string is attacker-controlled metadata until the
// signature is checked, and breadth here buys nothing — the verifier
// only ever needs the two forms the pipeline has actually produced.
const (
	sbomPredicateCycloneDX       = "https://cyclonedx.org/schema/bom-1.5"
	sbomPredicateCycloneDXLegacy = "https://cyclonedx.org/schema/bom"
)

// isSBOMPredicateType accepts exactly the CycloneDX 1.5 predicate and the
// legacy unversioned CycloneDX predicate (see the const block above).
func isSBOMPredicateType(predicateType string) bool {
	return predicateType == sbomPredicateCycloneDX ||
		predicateType == sbomPredicateCycloneDXLegacy
}

// verifySBOM verifies a signed SBOM attestation from the same release and the
// same pinned identity as the checksum signature. It uses the same sigstore-go
// verifier (Fulcio chain, Rekor proof/SET, signing time, issuer, workflow
// identity) and additionally requires the in-toto subject digest to bind to
// the exact artifact bytes and the predicate to be an accepted CycloneDX
// SBOM predicate (exactly bom-1.5, or the legacy unversioned bom).
func verifySBOM(ctx context.Context, cfg Config, artifact, sbomBundleBytes []byte) error {
	if len(strings.TrimSpace(string(sbomBundleBytes))) == 0 {
		return ErrMissingSBOM
	}
	entity, err := loadBundle(sbomBundleBytes)
	if err != nil {
		return err
	}
	result, err := verifyBundle(ctx, cfg, artifact, entity)
	if err != nil {
		return err
	}
	if result.Statement == nil || !isSBOMPredicateType(result.Statement.PredicateType) {
		return fmt.Errorf("%w: SBOM attestation has an unsupported predicate type", ErrInvalidSignature)
	}
	return nil
}
