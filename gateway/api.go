package gateway

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const apiPrefix = "/api/v1/"

type apiOperations map[string]func(context.Context, []byte) (any, error)

type missingGrant string

func (g missingGrant) Error() string { return string(g) + " grant required" }

// Both transports use the same input schema, grant checks and typed operation.
func registerOperation[In, Out any](
	server *mcp.Server, api apiOperations, tool *mcp.Tool, grants []string,
	run func(context.Context, Principal, In) (Out, error),
) {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	validator, err := schema.Resolve(nil)
	if err != nil {
		panic(err)
	}
	tool.InputSchema = schema
	call := func(ctx context.Context, input In) (Out, error) {
		var zero Out
		p, ok := principalFromContext(ctx)
		if !ok {
			return zero, errAccessDenied
		}
		for _, grant := range grants {
			if !p.HasGrant(grant) {
				return zero, missingGrant(grant)
			}
		}
		return run(ctx, p, input)
	}
	mcp.AddTool(server, tool, func(ctx context.Context, _ *mcp.CallToolRequest, input In) (*mcp.CallToolResult, Out, error) {
		out, err := call(ctx, input)
		if err != nil {
			if status, _ := operationError(err); status == http.StatusServiceUnavailable {
				err = errors.New("storage unavailable")
			}
		}
		return nil, out, err
	})
	if api == nil {
		return
	}
	api[apiPrefix+strings.TrimPrefix(tool.Name, "handsetbridge_")] = func(ctx context.Context, body []byte) (any, error) {
		// Validate the object before Go zero values hide omitted fields or nulls.
		var object map[string]any
		var input In
		if jsonv2.Unmarshal(body, &object) != nil || object == nil || validator.Validate(object) != nil ||
			jsonv2.Unmarshal(body, &input) != nil {
			return nil, errInvalidArgument
		}
		return call(ctx, input)
	}
}

func (api apiOperations) handler(keys APIKeyRepository) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		fail := func(status int, code string) {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]map[string]string{"error": {"code": code}})
		}
		op := api[r.URL.Path]
		switch {
		case r.TLS == nil:
			fail(http.StatusBadRequest, "TLS_REQUIRED")
			return
		case len(r.Header.Values("Origin")) != 0:
			fail(http.StatusForbidden, "ORIGIN_FORBIDDEN")
			return
		case op == nil:
			fail(http.StatusNotFound, "NOT_FOUND")
			return
		case r.Method != http.MethodPost:
			w.Header().Set("Allow", "POST")
			fail(http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
			return
		case r.URL.RawQuery != "":
			fail(http.StatusBadRequest, "INVALID_ARGUMENT")
			return
		}
		fields := strings.Fields(r.Header.Get("Authorization"))
		if len(r.Header.Values("Authorization")) != 1 || len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
			fail(http.StatusUnauthorized, "UNAUTHORIZED")
			return
		}
		p, ok, err := authenticateAPIKey(r.Context(), keys, fields[1], time.Now())
		if err != nil {
			fail(http.StatusServiceUnavailable, "UNAVAILABLE")
			return
		}
		if !ok {
			fail(http.StatusUnauthorized, "UNAUTHORIZED")
			return
		}
		mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || len(r.Header.Values("Content-Type")) != 1 || mediaType != "application/json" ||
			len(params) != 0 && (len(params) != 1 || !strings.EqualFold(params["charset"], "utf-8")) ||
			len(r.Header.Values("Content-Encoding")) != 0 {
			fail(http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxOperationRequestBytes))
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			fail(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
			return
		}
		if err != nil {
			fail(http.StatusBadRequest, "INVALID_ARGUMENT")
			return
		}
		ctx := context.WithValue(r.Context(), principalContextKey{}, p)
		out, err := op(ctx, body)
		if err != nil {
			fail(operationError(err))
			return
		}
		result, err := json.Marshal(out)
		if err != nil {
			fail(http.StatusServiceUnavailable, "UNAVAILABLE")
			return
		}
		_, _ = w.Write(result)
	})
}

// Never include raw validation, request or storage errors in API responses.
func operationError(err error) (int, string) {
	if grant, ok := errors.AsType[missingGrant](err); ok {
		return http.StatusForbidden, strings.ToUpper(string(grant)) + "_GRANT_REQUIRED"
	}
	switch {
	case errors.Is(err, errAccessDenied):
		return http.StatusForbidden, "FORBIDDEN"
	case errors.Is(err, errInvalidArgument):
		return http.StatusBadRequest, "INVALID_ARGUMENT"
	case errors.Is(err, errCommandNotFound):
		return http.StatusNotFound, "NOT_FOUND"
	case errors.Is(err, errConversationChanged):
		return http.StatusConflict, "CONVERSATIONS_CHANGED"
	case errors.Is(err, errRateLimited):
		return http.StatusTooManyRequests, "RATE_LIMITED"
	case errors.Is(err, errContactNotFound):
		return http.StatusNotFound, errContactNotFound.Error()
	case errors.Is(err, errAmbiguousContact):
		return http.StatusConflict, errAmbiguousContact.Error()
	case errors.Is(err, errAmbiguousNumber):
		return http.StatusConflict, errAmbiguousNumber.Error()
	}
	for _, conflict := range []error{
		errDeviceOffline, errSendingPaused, errSIMUnavailable, errIdempotencyConflict, errTooLate,
		errContactEditsDisabled, errContactExists,
	} {
		if errors.Is(err, conflict) {
			return http.StatusConflict, conflict.Error()
		}
	}
	return http.StatusServiceUnavailable, "UNAVAILABLE"
}
