// Package node implements the language-independent node execution contract.
package node

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"
	"github.com/microsoft/brewlet/pkg/artifact"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	specs "github.com/opencontainers/runtime-spec/specs-go"
)

var (
	idPattern     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	uidPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,127}$`)
	digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
)

type Error struct{ Reason, Detail string }

func (e *Error) Error() string            { return e.Reason + ": " + e.Detail }
func failure(reason, detail string) error { return &Error{reason, detail} }
func ValidateID(id string) error {
	if len(id) > 55 || !idPattern.MatchString(id) {
		return failure("InvalidRuntimeImageID", id)
	}
	return nil
}

type Metadata struct {
	ID             string           `json:"id"`
	InventoryUID   string           `json:"inventoryUID"`
	Generation     int64            `json:"generation"`
	SourceDigest   string           `json:"sourceDigest"`
	ManifestDigest string           `json:"manifestDigest"`
	Platform       ocispec.Platform `json:"platform"`
	Env            []string         `json:"env"`
	// Entrypoint and Cmd are the approved runtime image's ENTRYPOINT and CMD.
	// The application launch request is composed onto them like a Dockerfile
	// built FROM the runtime image.
	Entrypoint []string `json:"entrypoint,omitempty"`
	Cmd        []string `json:"cmd,omitempty"`
	// ExecutionConfigKnown distinguishes new metadata with an empty config
	// from older records that did not capture the runtime's process config.
	ExecutionConfigKnown bool              `json:"executionConfigKnown,omitempty"`
	UID                  uint32            `json:"uid"`
	GID                  uint32            `json:"gid"`
	VolumeMountPaths     []string          `json:"volumeMountPaths,omitempty"`
	Home                 string            `json:"home"`
	Homes                map[uint32]string `json:"homes"`
	ValidatedAt          time.Time         `json:"validatedAt"`
}

func (m Metadata) Validate() error {
	if err := ValidateID(m.ID); err != nil {
		return err
	}
	if !uidPattern.MatchString(m.InventoryUID) || m.Generation < 1 ||
		!digestPattern.MatchString(m.SourceDigest) || !digestPattern.MatchString(m.ManifestDigest) ||
		m.Platform.OS != "linux" || m.Platform.Architecture == "" || m.UID == 0 || m.GID == 0 || m.UID == ^uint32(0) || m.GID == ^uint32(0) {
		return fmt.Errorf("invalid runtime metadata")
	}
	if err := ValidateVolumeMountPaths(m.VolumeMountPaths); err != nil {
		return err
	}
	for _, arg := range append(append([]string(nil), m.Entrypoint...), m.Cmd...) {
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("invalid runtime ENTRYPOINT or CMD")
		}
	}
	_, err := runtimeEnvironment(m.Env)
	return err
}

type Authorization struct {
	ID                string    `json:"id"`
	InventoryUID      string    `json:"inventoryUID"`
	Generation        int64     `json:"generation"`
	Digest            string    `json:"digest"`
	ProfileUID        string    `json:"profileUID"`
	ProfileGeneration int64     `json:"profileGeneration"`
	ExpiresAt         time.Time `json:"expiresAt"`
	Revoked           bool      `json:"revoked"`
	Install           string    `json:"install"`
	State             string    `json:"state"`
	// Generations lists the approved generations of this epoch that a pinned
	// task may still start. Generation/Digest is always implicitly included.
	Generations []AuthorizedGeneration `json:"generations,omitempty"`
	// RevokedGenerations is append-only within an epoch; a listed generation
	// is never authorized, installed or substituted again.
	RevokedGenerations []int64 `json:"revokedGenerations,omitempty"`
}

type AuthorizedGeneration struct {
	Generation int64  `json:"generation"`
	Digest     string `json:"digest"`
}

// GenerationRevoked reports whether generation is permanently revoked.
func (a Authorization) GenerationRevoked(generation int64) bool {
	return slices.Contains(a.RevokedGenerations, generation)
}

// Authorizes returns the digest approved for generation when it is still
// startable in this epoch.
func (a Authorization) Authorizes(generation int64) (string, bool) {
	if generation < 1 || a.GenerationRevoked(generation) {
		return "", false
	}
	if generation == a.Generation {
		return a.Digest, true
	}
	for _, g := range a.Generations {
		if g.Generation == generation {
			return g.Digest, true
		}
	}
	return "", false
}

// Target is the newest startable generation: the one eager installation keeps
// current and unpinned resolution uses.
func (a Authorization) Target() (AuthorizedGeneration, bool) {
	var target AuthorizedGeneration
	if digest, ok := a.Authorizes(a.Generation); ok {
		return AuthorizedGeneration{Generation: a.Generation, Digest: digest}, true
	}
	for _, g := range a.Generations {
		if g.Generation > target.Generation && !a.GenerationRevoked(g.Generation) {
			target = g
		}
	}
	return target, target.Generation > 0
}

func (a Authorization) validGenerations() bool {
	seen := map[int64]string{a.Generation: a.Digest}
	for _, g := range a.Generations {
		if g.Generation < 1 || g.Generation > a.Generation || !digestPattern.MatchString(g.Digest) {
			return false
		}
		if digest, ok := seen[g.Generation]; ok && digest != g.Digest {
			return false
		}
		seen[g.Generation] = g.Digest
	}
	for _, g := range a.RevokedGenerations {
		if g < 1 || g > a.Generation {
			return false
		}
	}
	return true
}

// Pin is the exact runtime generation a workload revision was admitted with.
type Pin struct {
	ID           string `json:"id"`
	InventoryUID string `json:"inventoryUID"`
	Generation   int64  `json:"generation"`
	Digest       string `json:"digest"`
}

func (p Pin) Validate(id string) error {
	if p.ID != id || !uidPattern.MatchString(p.InventoryUID) || p.Generation <= 0 || !digestPattern.MatchString(p.Digest) {
		return failure("InvalidRuntimeGeneration", "invalid runtime generation pin")
	}
	return nil
}

// ParsePin parses a runtime-generation annotation. A missing pin is an error:
// every Brewlet container starts an exact admitted generation.
func ParsePin(raw, id string) (Pin, error) {
	var p Pin
	if raw == "" {
		return p, failure("RuntimeGenerationPinMissing", id)
	}
	if err := strictJSON([]byte(raw), &p); err != nil {
		return p, failure("InvalidRuntimeGeneration", "invalid runtime generation pin")
	}
	return p, p.Validate(id)
}

type Lease struct {
	TaskMounts *TaskMounts `json:"taskMounts,omitempty"`
	TaskID     string      `json:"taskID"`
	Namespace  string      `json:"namespace"`
	Metadata   Metadata    `json:"runtime"`
	AcquiredAt time.Time   `json:"acquiredAt"`
}

type InitialState struct {
	Application  ApplicationIdentity `json:"application"`
	Lease        Lease               `json:"lease"`
	Process      specs.Process       `json:"process"`
	LayerRoots   []string            `json:"layerRoots,omitempty"`
	ContentRoots []string            `json:"contentRoots,omitempty"`
}

type ApplicationIdentity struct {
	Reference      string           `json:"reference"`
	RootDigest     string           `json:"rootDigest"`
	ManifestDigest string           `json:"manifestDigest"`
	ConfigDigest   string           `json:"configDigest"`
	Platform       ocispec.Platform `json:"platform"`
}

func (a ApplicationIdentity) Validate() error {
	named, err := reference.ParseNormalizedNamed(a.Reference)
	if err != nil {
		return fmt.Errorf("invalid protected application reference")
	}
	if _, tagged := named.(reference.Tagged); tagged {
		return fmt.Errorf("tagged protected application reference")
	}
	if _, canonical := named.(reference.Canonical); !canonical || named.String() != a.Reference {
		return fmt.Errorf("canonical protected application reference required")
	}
	if !digestPattern.MatchString(a.RootDigest) || !digestPattern.MatchString(a.ManifestDigest) ||
		!digestPattern.MatchString(a.ConfigDigest) || !strings.HasSuffix(a.Reference, "@"+a.RootDigest) {
		return fmt.Errorf("incomplete protected application identity")
	}
	_, err = artifact.ParsePlatform(a.Platform.OS + "/" + a.Platform.Architecture + applicationVariant(a.Platform.Variant))
	return err
}

func applicationVariant(value string) string {
	if value == "" {
		return ""
	}
	return "/" + value
}

type EvidenceRequest struct {
	AllRuntime bool   `json:"allRuntime"`
	Lease      Lease  `json:"lease"`
	Path       string `json:"path,omitempty"`
	// Layout is omitted on standard hosts, so older installed shims accept the request.
	Layout string `json:"layout,omitempty"`
}
type EvidenceResponse struct {
	Gone  bool   `json:"gone"`
	Error string `json:"error,omitempty"`
}

const RevocationsAnnotation = "brewlet.sh/runtime-revocations"

type RevocationReceipt struct {
	InventoryUID           string    `json:"inventoryUID"`
	Generation             int64     `json:"generation"`
	Digest                 string    `json:"digest"`
	ProfileUID             string    `json:"profileUID"`
	ProfileGeneration      int64     `json:"profileGeneration"`
	NodeUID                string    `json:"nodeUID"`
	RevokedAt              time.Time `json:"revokedAt"`
	AuthorizationExpiresAt time.Time `json:"authorizationExpiresAt"`
	RootsCleaned           bool      `json:"rootsCleaned"`
}

// DecodeStrict decodes one JSON object, rejecting unknown, duplicate and
// case-variant member names exactly as node-local annotations are parsed.
func DecodeStrict(data []byte, v any) error { return strictJSON(data, v) }

func strictJSON(data []byte, v any) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	return artifact.StrictJSON(data, v)
}
