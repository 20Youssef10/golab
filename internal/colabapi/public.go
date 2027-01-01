package colabapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Public API long-running operation models (client.py::Status / Operation).
type publicStatus struct {
	Code    int              `json:"code"`
	Message string           `json:"message"`
	Details []map[string]any `json:"details,omitempty"`
}

type publicOperation struct {
	Name     string          `json:"name"`
	Done     bool            `json:"done"`
	Metadata map[string]any  `json:"metadata,omitempty"`
	Error    *publicStatus   `json:"error,omitempty"`
	Response json.RawMessage `json:"response,omitempty"`
}

type publicRuntimeSpec struct {
	Variant     string `json:"variant"`
	Accelerator string `json:"accelerator"`
	Shape       string `json:"shape"`
}

// ErrRuntimeHardwareMismatch marks an already-existing runtime whose hardware
// differs from the requested variant/accelerator/shape. Reattaching to it would
// silently change the run's machine (and price), so we fail instead (§3.19).
var ErrRuntimeHardwareMismatch = errors.New("existing runtime hardware does not match request")

// HardwareMismatchError is the typed form of ErrRuntimeHardwareMismatch. Its
// fields describe hardware only: no tokens, resource names or free-form server
// text are copied in, so it is safe to log and to surface to the CLI.
type HardwareMismatchError struct {
	Requested string
	Existing  string
}

func (e *HardwareMismatchError) Error() string {
	return fmt.Sprintf("%s: requested %s, existing %s", ErrRuntimeHardwareMismatch, e.Requested, e.Existing)
}

func (e *HardwareMismatchError) Unwrap() error { return ErrRuntimeHardwareMismatch }

// requestedPublicHardware is the wire form of the caller's validated intent.
// Unset accelerator means NONE upstream, matching the tunnel path's default.
func requestedPublicHardware(req AssignRequest) publicRuntimeSpec {
	acc := string(req.Accelerator)
	if acc == "" {
		acc = string(AccelNone)
	}
	return publicRuntimeSpec{
		Variant:     publicVariant(req.Variant),
		Accelerator: acc,
		Shape:       publicShape(req.Shape),
	}
}

// existingPublicHardware normalises the wire form returned by GET. The Public
// API may omit the spec fields or use *_UNSPECIFIED; mapPublicRuntime treats
// those as CPU/NONE/STANDARD, so we compare against the same defaults.
func existingPublicHardware(rt publicRuntime) publicRuntimeSpec {
	spec := publicRuntimeSpec{
		Variant:     rt.RuntimeSpec.Variant,
		Accelerator: rt.RuntimeSpec.Accelerator,
		Shape:       rt.RuntimeSpec.Shape,
	}
	switch spec.Variant {
	case "", "VARIANT_UNSPECIFIED":
		spec.Variant = "VARIANT_CPU"
	}
	if spec.Accelerator == "" {
		spec.Accelerator = string(AccelNone)
	}
	switch spec.Shape {
	case "", "SHAPE_UNSPECIFIED":
		spec.Shape = "SHAPE_STANDARD"
	}
	return spec
}

func describePublicHardware(spec publicRuntimeSpec) string {
	return fmt.Sprintf("variant=%s accelerator=%s shape=%s", spec.Variant, spec.Accelerator, spec.Shape)
}

// verifyReattachHardware gates every path that reattaches to an existing
// runtime (operation code 6 and the uncertain-POST GET reconciliation).
func verifyReattachHardware(req AssignRequest, rt publicRuntime) error {
	want := requestedPublicHardware(req)
	got := existingPublicHardware(rt)
	if want == got {
		return nil
	}
	return &HardwareMismatchError{
		Requested: describePublicHardware(want),
		Existing:  describePublicHardware(got),
	}
}

// maxPublicAssignPolls bounds the LRO wait loop. Each :wait call may block for
// 30 s server-side, so this is at most ~5 minutes of wall time; the caller's
// context and the client's explicit per-request timeout still apply.
const maxPublicAssignPolls = 10

func publicVariant(v Variant) string {
	switch v {
	case VariantGPU:
		return "VARIANT_GPU"
	case VariantTPU:
		return "VARIANT_TPU"
	default:
		return "VARIANT_CPU"
	}
}

func publicShape(s Shape) string {
	if s == ShapeHighRAM {
		return "SHAPE_HIGHMEM"
	}
	return "SHAPE_STANDARD"
}

// runtimeNamePath normalises a runtime name or bare id into the Public API
// resource path. Accepts "runtimes/r-…", "r-…" and "/v1beta/runtimes/r-…".
// runtimeNamePath validates a runtime name or bare id and returns its
// Public API resource path. Accepts "runtimes/r-…", "r-…" and
// "/v1beta/runtimes/r-…".
//
// The name comes from the server (directly, or persisted from an earlier
// response), so it is untrusted path input exactly like an operation name
// and gets the same treatment as escapeOperationName: it must be a plain
// relative path of safe segments — no query or fragment markers, no
// backslashes or NUL, no empty, "." or ".." segments — and additionally no
// percent-escapes, because a "%2e%2e" or "%2f" segment is a traversal or a
// separator once the server decodes it even though it looks literal here.
// Anything else is rejected rather than spliced into a GET or DELETE target,
// so a hostile or corrupt server cannot redirect the request.
func runtimeNamePath(name string) (string, error) {
	name = strings.TrimPrefix(strings.TrimSpace(name), "/")
	name = strings.TrimPrefix(name, "v1beta/")
	if name == "" || strings.ContainsAny(name, "?#\\%\x00") {
		return "", fmt.Errorf("%w: invalid runtime name", ErrUnexpectedResponse)
	}
	if !strings.HasPrefix(name, "runtimes/") {
		name = "runtimes/" + name
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: invalid runtime name", ErrUnexpectedResponse)
		}
		parts[i] = url.PathEscape(part)
	}
	return "/v1beta/" + strings.Join(parts, "/"), nil
}

// assignPublic implements docs/public_api_migration_plan.md §5:
// POST /v1beta/runtimes?runtimeId=…&requestId=… with {"runtimeSpec": …},
// followed by GET /v1/{op}:wait?timeout=30s until the Operation is done.
func (c *client) assignPublic(ctx context.Context, req AssignRequest) (*AssignmentResponse, error) {
	runtimeID := req.NotebookHash.RuntimeID()
	body, err := json.Marshal(struct {
		RuntimeSpec publicRuntimeSpec `json:"runtimeSpec"`
	}{RuntimeSpec: publicRuntimeSpec{
		Variant:     publicVariant(req.Variant),
		Accelerator: string(req.Accelerator),
		Shape:       publicShape(req.Shape),
	}})
	if err != nil {
		return nil, err
	}
	// AIP-155: one stable id per logical operation. Retry attempts must reuse
	// it so a delayed first POST cannot create a second runtime.
	requestID := uuid.NewString()
	var op publicOperation
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, c.cancelAssignOnContext(ctx, "", runtimeID)
		}
		u := c.publicURL("/v1beta/runtimes", url.Values{
			"runtimeId": {runtimeID},
			"requestId": {requestID},
		})
		err := c.doRequest(ctx, http.MethodPost, u, requestOptions{
			contentType: "application/json",
			body:        bytes.NewReader(body),
			parse:       func(b []byte) error { return json.Unmarshal(b, &op) },
		})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			// No operation name is known yet: ask the server to drop the
			// provisioning runtime (allowMissing DELETE) on a background
			// context so Ctrl+C cannot abandon a billable VM silently.
			return nil, c.cancelAssignOnContext(ctx, "", runtimeID)
		}
		if !isPublicTransient(err) {
			return nil, mapAssignError(err, req)
		}
		if attempt >= c.retries {
			// Mirror the tunnel path's reconcileFinal: the final POST may
			// have created the runtime before its response was lost, so
			// reconcile once with GET before reporting the failure,
			// otherwise a billed runtime is orphaned with no session.
			res, recErr := c.reconcilePublic(ctx, req, runtimeID)
			if recErr != nil {
				return nil, recErr
			}
			if res != nil {
				return res, nil
			}
			return nil, err
		}
		if err := c.sleep(ctx, backoffDelay(c.backoff, attempt)); err != nil {
			if ctx.Err() != nil {
				return nil, c.cancelAssignOnContext(ctx, "", runtimeID)
			}
			return nil, err
		}
		// An uncertain POST may have created the runtime. The id is derived
		// from the notebook hash, so a GET reconciles before we POST again.
		res, recErr := c.reconcilePublic(ctx, req, runtimeID)
		if recErr != nil {
			return nil, recErr
		}
		if res != nil {
			return res, nil
		}
	}
	return c.waitPublicOperation(ctx, req, &op)
}

// reconcilePublic looks up the runtime derived from the notebook hash. It
// returns (nil, nil) when no runtime is visible yet, a hardware-mismatch
// error when one exists with different hardware, and a reattached
// assignment when one matches the request.
func (c *client) reconcilePublic(ctx context.Context, req AssignRequest, runtimeID string) (*AssignmentResponse, error) {
	rt, getErr := c.getRuntimePublic(ctx, runtimeID)
	if getErr != nil || rt.Name == "" {
		return nil, nil
	}
	if err := verifyReattachHardware(req, rt); err != nil {
		return nil, err
	}
	out := mapPublicRuntime(rt, time.Now())
	return &AssignmentResponse{
		Accelerator: out.Accelerator, Endpoint: out.Endpoint,
		RuntimeName: out.RuntimeName, RuntimeProxyInfo: out.RuntimeProxyInfo,
		Variant: out.Variant, Reattached: true,
	}, nil
}

// escapeOperationName validates and path-escapes a server-returned
// operation name before it is spliced into a /v1/{name}:verb URL. The name
// must be a plain relative path of safe segments (no query/fragment,
// no "..", no backslashes); anything else is rejected rather than letting
// a hostile or corrupt server redirect the request.
func escapeOperationName(raw string) (string, error) {
	name := strings.TrimPrefix(strings.TrimSpace(raw), "/")
	if name == "" || strings.ContainsAny(name, "?#\\\x00") {
		return "", fmt.Errorf("%w: invalid operation name", ErrUnexpectedResponse)
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", fmt.Errorf("%w: invalid operation name", ErrUnexpectedResponse)
		}
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/"), nil
}

// cancelPublicOperation issues Operations.Cancel (POST /v1/{op}:cancel).
func (c *client) cancelPublicOperation(ctx context.Context, opName string) error {
	name, err := escapeOperationName(opName)
	if err != nil {
		return err
	}
	u := c.publicURL("/v1/"+name+":cancel", nil)
	return c.doRequest(ctx, http.MethodPost, u, requestOptions{
		contentType: "application/json",
		body:        bytes.NewReader([]byte("{}")),
	})
}

// cancelAssignOnContext converts a context cancellation during a Public
// API assign into ErrOperationCancelled, first issuing the best cleanup
// the model supports on a fresh background context: Operations.Cancel
// when the operation name is known, otherwise an allowMissing DELETE of
// the deterministic runtime id. A cleanup failure is reported in the
// returned error, never swallowed silently.
func (c *client) cancelAssignOnContext(ctx context.Context, opName, runtimeID string) error {
	ctxErr := ctx.Err()
	if ctxErr == nil {
		return nil
	}
	bg, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	target := opName
	var cancelErr error
	if opName != "" {
		cancelErr = c.cancelPublicOperation(bg, opName)
	} else {
		target = runtimeID
		cancelErr = c.unassignPublic(bg, runtimeID, "")
	}
	if cancelErr != nil {
		return fmt.Errorf("%w: %w: cancelling provisioning %q also failed: %w", ErrOperationCancelled, ctxErr, target, cancelErr)
	}
	return fmt.Errorf("%w: %w: provisioning %q cancelled", ErrOperationCancelled, ctxErr, target)
}

func (c *client) waitPublicOperation(ctx context.Context, req AssignRequest, op *publicOperation) (*AssignmentResponse, error) {
	transient := 0
	for polls := 0; polls <= maxPublicAssignPolls; polls++ {
		if ctx.Err() != nil {
			return nil, c.cancelAssignOnContext(ctx, op.Name, req.NotebookHash.RuntimeID())
		}
		if op.Done {
			if op.Error != nil {
				return c.mapOperationError(ctx, req, op.Error)
			}
			var rt publicRuntime
			if len(op.Response) > 0 {
				if err := json.Unmarshal(op.Response, &rt); err != nil {
					return nil, fmt.Errorf("%w: decode operation response: %w", ErrUnexpectedResponse, err)
				}
			}
			if rt.Name == "" {
				return nil, fmt.Errorf("%w: operation response has no runtime", ErrUnexpectedResponse)
			}
			out := mapPublicRuntime(rt, time.Now())
			return &AssignmentResponse{
				Accelerator:      out.Accelerator,
				Endpoint:         out.Endpoint,
				RuntimeName:      out.RuntimeName,
				RuntimeProxyInfo: out.RuntimeProxyInfo,
				Variant:          out.Variant,
			}, nil
		}
		if op.Name == "" {
			return nil, fmt.Errorf("%w: operation has no name", ErrUnexpectedResponse)
		}
		name, escErr := escapeOperationName(op.Name)
		if escErr != nil {
			return nil, escErr
		}
		u := c.publicURL("/v1/"+name+":wait", url.Values{"timeout": {"30s"}})
		var next publicOperation
		err := c.doRequest(ctx, http.MethodGet, u, requestOptions{
			parse: func(b []byte) error { return json.Unmarshal(b, &next) },
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, c.cancelAssignOnContext(ctx, op.Name, req.NotebookHash.RuntimeID())
			}
			if !isPublicTransient(err) {
				return nil, mapAssignError(err, req)
			}
			if transient >= c.retries {
				return nil, err
			}
			if err := c.sleep(ctx, backoffDelay(c.backoff, transient)); err != nil {
				if ctx.Err() != nil {
					return nil, c.cancelAssignOnContext(ctx, op.Name, req.NotebookHash.RuntimeID())
				}
				return nil, err
			}
			transient++
			continue
		}
		transient = 0
		op = &next
	}
	return nil, fmt.Errorf("%w: public assign operation %q did not complete after %d polls",
		ErrUnexpectedResponse, op.Name, maxPublicAssignPolls)
}

func isPublicTransient(err error) bool {
	if errors.Is(err, ErrResourceExhausted) || errors.Is(err, ErrUnavailable) {
		return true
	}
	if se := statusOf(err); se != nil {
		return retryableStatus(se.Code)
	}
	return isTimeout(err)
}

// mapOperationError maps the LRO error codes from the migration plan:
// 9 → too many assignments, 6 → already-exists recovery, 3/7 → 400/403,
// 8/14 → retryable typed errors. The server message is free-form text that
// may embed credentials, so it only ever reaches an error (or a
// StatusError.Body) after the same redaction pass applied to HTTP bodies.
func (c *client) mapOperationError(ctx context.Context, req AssignRequest, st *publicStatus) (*AssignmentResponse, error) {
	msg := redactBody([]byte(st.Message))
	switch st.Code {
	case 9: // FAILED_PRECONDITION
		return nil, fmt.Errorf("%w: %s", ErrTooManyAssignments, msg)
	case 8: // RESOURCE_EXHAUSTED → HTTP 429, retryable
		return nil, fmt.Errorf("%w: %w", ErrResourceExhausted, &StatusError{
			Code: http.StatusTooManyRequests, Body: msg,
			Method: http.MethodPost, Path: "/v1beta/runtimes",
		})
	case 14: // UNAVAILABLE → HTTP 503, retryable
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, &StatusError{
			Code: http.StatusServiceUnavailable, Body: msg,
			Method: http.MethodPost, Path: "/v1beta/runtimes",
		})
	case 6: // ALREADY_EXISTS
		rt, err := c.getRuntimePublic(ctx, req.NotebookHash.RuntimeID())
		if err != nil {
			return nil, err
		}
		if err := verifyReattachHardware(req, rt); err != nil {
			return nil, err
		}
		out := mapPublicRuntime(rt, time.Now())
		return &AssignmentResponse{
			Accelerator:      out.Accelerator,
			Endpoint:         out.Endpoint,
			RuntimeName:      out.RuntimeName,
			RuntimeProxyInfo: out.RuntimeProxyInfo,
			Variant:          out.Variant,
			Reattached:       true,
		}, nil
	case 3: // INVALID_ARGUMENT → HTTP 400 (entitlement handlers expect this)
		return nil, mapAssignError(&StatusError{
			Code: http.StatusBadRequest, Body: msg,
			Method: http.MethodPost, Path: "/v1beta/runtimes",
		}, req)
	case 7: // PERMISSION_DENIED → HTTP 403
		return nil, &StatusError{
			Code: http.StatusForbidden, Body: msg,
			Method: http.MethodPost, Path: "/v1beta/runtimes",
		}
	default:
		return nil, fmt.Errorf("%w: public assign operation failed (code %d): %s",
			ErrUnexpectedResponse, st.Code, msg)
	}
}

func (c *client) getRuntimePublic(ctx context.Context, runtimeID string) (publicRuntime, error) {
	// runtimeID is derived from the notebook hash, so validation cannot
	// fail here; the check is kept so every runtime path goes through it.
	p, err := runtimeNamePath(runtimeID)
	if err != nil {
		return publicRuntime{}, err
	}
	u := c.publicURL(p, nil)
	var rt publicRuntime
	err = c.doRequest(ctx, http.MethodGet, u, requestOptions{
		parse: func(b []byte) error { return json.Unmarshal(b, &rt) },
	})
	return rt, err
}

// unassignPublic implements DELETE /v1beta/{name}?allowMissing=true. The
// Public API identifies a runtime by its resource name, not the tunnel
// endpoint, so we resolve the name first when the caller did not supply it.
// The name is validated and escaped by runtimeNamePath before it reaches
// the URL; an unsafe name is an error and nothing is sent.
func (c *client) unassignPublic(ctx context.Context, endpoint, runtimeName string) error {
	name := runtimeName
	if name == "" {
		if strings.HasPrefix(endpoint, "runtimes/") || strings.HasPrefix(endpoint, "r-") {
			name = endpoint
		} else {
			listed, err := c.listPublic(ctx)
			if err != nil {
				return err
			}
			for _, a := range listed {
				if endpoint != "" && a.Endpoint == endpoint {
					name = a.RuntimeName
					break
				}
			}
		}
	}
	if name == "" {
		// Not found: allowMissing=true means the runtime is already gone.
		return nil
	}
	p, err := runtimeNamePath(name)
	if err != nil {
		return err
	}
	u := c.publicURL(p, url.Values{"allowMissing": {"true"}})
	return c.doRequest(ctx, http.MethodDelete, u, requestOptions{})
}
