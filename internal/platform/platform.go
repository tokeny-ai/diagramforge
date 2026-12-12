package platform

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	StatusBadRequest          = 400
	StatusUnauthorized        = 401
	StatusForbidden           = 403
	StatusNotFound            = 404
	StatusConflict            = 409
	StatusUnprocessableEntity = 422
)

// RequestContext is propagated through context.Context across all layers.
type RequestContext struct {
	RequestID      string
	TenantID       string
	ActorID        string
	ActorKind      string // user | guest | api_key | mcp | system
	WorkspaceRole  string // owner | editor | viewer | none
	KeyScopes      []string
	BoundDocID     string // mandatory single-doc binding when ActorKind == "guest"
	ShareTokenHash string
	ClientIP       string
	IdempotencyKey string
}

type ctxKey struct{}

func WithRequestContext(ctx context.Context, rc RequestContext) context.Context {
	return context.WithValue(ctx, ctxKey{}, rc)
}

func FromContext(ctx context.Context) (RequestContext, bool) {
	rc, ok := ctx.Value(ctxKey{}).(RequestContext)
	return rc, ok
}

// AppError represents a structured DiagramForge error matching 《03》§4.4.
type AppError struct {
	Code       string         `json:"code"`
	Message    string         `json:"message"`
	HTTPStatus int            `json:"-"`
	Retryable  bool           `json:"retryable"`
	Details    map[string]any `json:"details,omitempty"`
}

func (e *AppError) Error() string {
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func NewError(httpStatus int, code, msg string, retryable bool, details map[string]any) *AppError {
	return &AppError{
		Code:       code,
		Message:    msg,
		HTTPStatus: httpStatus,
		Retryable:  retryable,
		Details:    details,
	}
}

func ErrBadRequest(code, msg string, details map[string]any) *AppError {
	return NewError(StatusBadRequest, code, msg, false, details)
}

func ErrUnauthorized(code, msg string) *AppError {
	return NewError(StatusUnauthorized, code, msg, false, nil)
}

func ErrForbidden(code, msg string, details map[string]any) *AppError {
	return NewError(StatusForbidden, code, msg, false, details)
}

func ErrNotFound(code, msg string) *AppError {
	return NewError(StatusNotFound, code, msg, false, nil)
}

func ErrConflict(code, msg string, details map[string]any) *AppError {
	return NewError(StatusConflict, code, msg, false, details)
}

func ErrUnprocessable(code, msg string, details map[string]any) *AppError {
	return NewError(StatusUnprocessableEntity, code, msg, false, details)
}

const crockfordLower = "0123456789abcdefghjkmnpqrstvwxyz"

// NewID generates a time-ordered lowercase ULID with the given 3-letter prefix (e.g. "doc").
func NewID(prefix string) string {
	ms := uint64(time.Now().UnixMilli())
	var b [16]byte
	// 48-bit timestamp big-endian
	b[0] = byte(ms >> 40)
	b[1] = byte(ms >> 32)
	b[2] = byte(ms >> 24)
	b[3] = byte(ms >> 16)
	b[4] = byte(ms >> 8)
	b[5] = byte(ms)
	_, _ = rand.Read(b[6:])

	var out [26]byte
	// Encode 48-bit timestamp into 10 base32 chars
	out[0] = crockfordLower[(b[0]&224)>>5]
	out[1] = crockfordLower[b[0]&31]
	out[2] = crockfordLower[(b[1]&248)>>3]
	out[3] = crockfordLower[((b[1]&7)<<2)|((b[2]&192)>>6)]
	out[4] = crockfordLower[(b[2]&62)>>1]
	out[5] = crockfordLower[((b[2]&1)<<4)|((b[3]&240)>>4)]
	out[6] = crockfordLower[((b[3]&15)<<1)|((b[4]&128)>>7)]
	out[7] = crockfordLower[(b[4]&124)>>2]
	out[8] = crockfordLower[((b[4]&3)<<3)|((b[5]&224)>>5)]
	out[9] = crockfordLower[b[5]&31]

	// Encode 80-bit randomness into 16 base32 chars
	out[10] = crockfordLower[(b[6]&248)>>3]
	out[11] = crockfordLower[((b[6]&7)<<2)|((b[7]&192)>>6)]
	out[12] = crockfordLower[(b[7]&62)>>1]
	out[13] = crockfordLower[((b[7]&1)<<4)|((b[8]&240)>>4)]
	out[14] = crockfordLower[((b[8]&15)<<1)|((b[9]&128)>>7)]
	out[15] = crockfordLower[(b[9]&124)>>2]
	out[16] = crockfordLower[((b[9]&3)<<3)|((b[10]&224)>>5)]
	out[17] = crockfordLower[b[10]&31]
	out[18] = crockfordLower[(b[11]&248)>>3]
	out[19] = crockfordLower[((b[11]&7)<<2)|((b[12]&192)>>6)]
	out[20] = crockfordLower[(b[12]&62)>>1]
	out[21] = crockfordLower[((b[12]&1)<<4)|((b[13]&240)>>4)]
	out[22] = crockfordLower[((b[13]&15)<<1)|((b[14]&128)>>7)]
	out[23] = crockfordLower[(b[14]&124)>>2]
	out[24] = crockfordLower[((b[14]&3)<<3)|((b[15]&224)>>5)]
	out[25] = crockfordLower[b[15]&31]

	return prefix + "_" + string(out[:])
}

// RandomHex returns n random bytes encoded as lowercase hex.
func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	const hexChars = "0123456789abcdef"
	res := make([]byte, n*2)
	for i, v := range b {
		res[i*2] = hexChars[v>>4]
		res[i*2+1] = hexChars[v&0x0f]
	}
	return string(res)
}

// Q2 quantizes a float64 to 0.01 precision without FMA contraction drift (matching JS Math.floor(v*100+0.5)/100).
func Q2(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	scaled := float64(v * 100.0)
	q := math.Floor(scaled+0.5) / 100.0
	if q == 0 {
		return 0 // normalize -0.0
	}
	return q
}

// FNV1a32 computes deterministic 32-bit FNV-1a hash (used for roughSeed & advisory lock keys).
func FNV1a32(s string) uint32 {
	const (
		offset32 = 2166136261
		prime32  = 16777619
	)
	var h uint32 = offset32
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= prime32
	}
	return h
}

// HasScope checks whether scopes contain the required action (supporting exact or domain:admin).
func HasScope(scopes []string, required string) bool {
	if len(scopes) == 0 {
		return true
	}
	parts := strings.SplitN(required, ":", 2)
	domainAdmin := ""
	if len(parts) == 2 {
		domainAdmin = parts[0] + ":admin"
	}
	for _, s := range scopes {
		if s == required || s == "*" || (domainAdmin != "" && s == domainAdmin) {
			return true
		}
	}
	return false
}

// UInt64FromBytes reads big-endian uint64 safely.
func UInt64FromBytes(b []byte) uint64 {
	if len(b) < 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b[:8])
}
