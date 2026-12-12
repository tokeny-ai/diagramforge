package codec

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/tokeny-ai/diagramforge/internal/graph"
	"github.com/tokeny-ai/diagramforge/internal/platform/ext"
)

var (
	pngMagic       = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	dfgITXtKeyword = []byte("DiagramForge-Scene")

	// Pooled single-concurrency Zstd encoder avoids repeated encoder goroutine/buffer allocation.
	dfgZstdEncoderPool = sync.Pool{
		New: func() any {
			zw, err := zstd.NewWriter(nil,
				zstd.WithEncoderLevel(zstd.SpeedDefault),
				zstd.WithEncoderConcurrency(1),
			)
			if err != nil {
				return nil
			}
			return zw
		},
	}
)

// CanonicalDFGEnvelope is the JSON payload stored inside the DiagramForge-Scene PNG iTXt chunk.
type CanonicalDFGEnvelope struct {
	Magic          string               `json:"magic"`
	FormatVersion  int                  `json:"formatVersion"`
	ExportedAt     int64                `json:"exportedAt"`
	AppVersion     string               `json:"appVersion"`
	ChecksumSHA256 string               `json:"checksumSha256"`
	Document       *graph.SceneDocument `json:"document"`
}

// rawDFGEnvelope preserves raw JSON document bytes so checksumSha256 is computed and verified
// directly over the exact embedded document bytes before unmarshaling into Go structs/maps.
type rawDFGEnvelope struct {
	Magic          string          `json:"magic"`
	FormatVersion  int             `json:"formatVersion"`
	ExportedAt     int64           `json:"exportedAt"`
	AppVersion     string          `json:"appVersion"`
	ChecksumSHA256 string          `json:"checksumSha256"`
	Document       json.RawMessage `json:"document"`
}

// ImportDfgPNG extracts and validates an embedded SceneDocument from a .dfg.png file.
func (s *DefaultCodecService) ImportDfgPNG(ctx context.Context, pngBytes []byte) (*ImportResult, error) {
	start := time.Now()
	if err := ctx.Err(); err != nil {
		return nil, errImp(statusGatewayTimeout, "DFG_IMP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}
	if len(pngBytes) == 0 {
		return nil, errImp(statusBadRequest, "DFG_IMP_EMPTY_CONTENT", "no_valid_elements", "empty png payload", nil)
	}
	if len(pngBytes) > MaxDfgPngRawBytes {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("dfg.png payload %d exceeds %d byte limit", len(pngBytes), MaxDfgPngRawBytes),
			map[string]any{"limitBytes": MaxDfgPngRawBytes})
	}

	doc, encoding, unpackedBytes, err := ExtractDfgFromPNG(pngBytes)
	if err != nil {
		return nil, err
	}

	var stats ImportStats
	stats.ChecksumVerified = true
	stats.UnpackedBytes = unpackedBytes
	for _, el := range doc.Elements {
		if el == nil || el.IsDeleted {
			continue
		}
		switch el.Type {
		case "edge":
			stats.Edges++
		case "group", "swimlane":
			stats.Containers++
		case "frame":
			stats.Frames++
		default:
			stats.Nodes++
		}
	}
	stats.DurationMs = time.Since(start).Milliseconds()

	return &ImportResult{
		Scene:           doc,
		DetectedDialect: "dfg_png:" + strings.ToLower(encoding),
		PageCount:       1,
		ImportedPages:   []int{0},
		Stats:           stats,
	}, nil
}

// EmbedDfgIntoPNGWithPolicy enforces watermark anti-leak guard (D05 §6.5):
// when wmSpec.Enforced == true, embedding editable source JSON into PNG is forbidden.
func EmbedDfgIntoPNGWithPolicy(pngBytes []byte, doc *graph.SceneDocument, encoding string, wmSpec ext.WatermarkSpec) ([]byte, error) {
	if wmSpec.Enforced {
		return nil, errExp(403, "DFG_QUOTA_WATERMARK_LOCKED", "watermark_override_forbidden",
			"embedding editable scene source into .dfg.png is forbidden while enforced watermark is active", nil)
	}
	return EmbedDfgIntoPNG(pngBytes, doc, encoding)
}

// EmbedDfgIntoPNG embeds doc into a valid PNG as a single DiagramForge-Scene iTXt chunk before IEND.
// encoding may be "DFG1" (default, Zstd) or "DFG2" (raw deflate compatible with browser CompressionStream).
func EmbedDfgIntoPNG(pngBytes []byte, doc *graph.SceneDocument, encoding string) ([]byte, error) {
	if len(pngBytes) < 8 || !bytes.Equal(pngBytes[:8], pngMagic) {
		return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_png_signature", "invalid PNG signature", nil)
	}
	if doc == nil {
		return nil, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "malformed_scene_or_text_layout", "nil scene document", nil)
	}

	docJSON, err := canonicalMarshalScene(doc)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_RENDER_FAILED", "json_marshal_error", err.Error(), nil)
	}
	docSum := sha256.Sum256(docJSON)
	env := rawDFGEnvelope{
		Magic:          "diagramforge.scene",
		FormatVersion:  1,
		ExportedAt:     time.Now().UnixMilli(),
		AppVersion:     "0.1.0",
		ChecksumSHA256: hex.EncodeToString(docSum[:]),
		Document:       json.RawMessage(docJSON),
	}
	envBytes, err := json.Marshal(env)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_RENDER_FAILED", "json_marshal_error", err.Error(), nil)
	}

	encMode := strings.ToUpper(strings.TrimSpace(encoding))
	if encMode == "" {
		encMode = "DFG1"
	}

	var payloadText string
	switch encMode {
	case "DFG1":
		var zw *zstd.Encoder
		if pooled := dfgZstdEncoderPool.Get(); pooled != nil {
			zw = pooled.(*zstd.Encoder)
		}
		if zw == nil {
			zw, err = zstd.NewWriter(nil,
				zstd.WithEncoderLevel(zstd.SpeedDefault),
				zstd.WithEncoderConcurrency(1),
			)
			if err != nil {
				return nil, err
			}
		}
		compressed := zw.EncodeAll(envBytes, make([]byte, 0, len(envBytes)/3))
		dfgZstdEncoderPool.Put(zw)
		payloadText = "DFG1:" + base64.StdEncoding.EncodeToString(compressed)

	case "DFG2":
		var buf bytes.Buffer
		fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(envBytes); err != nil {
			_ = fw.Close()
			return nil, err
		}
		if err := fw.Close(); err != nil {
			return nil, err
		}
		payloadText = "DFG2:" + base64.StdEncoding.EncodeToString(buf.Bytes())

	default:
		return nil, errExp(statusBadRequest, "DFG_EXP_UNSUPPORTED_FORMAT", "unsupported_dfg_encoding",
			fmt.Sprintf("unsupported dfg.png encoding %q", encoding), nil)
	}

	// Build iTXt chunk data:
	// Keyword ("DiagramForge-Scene") + 0x00 + CompressionFlag(0) + CompressionMethod(0) + LangTag("")+0x00 + TranslatedKey("")+0x00 + Text
	var itxtData bytes.Buffer
	itxtData.Write(dfgITXtKeyword)
	itxtData.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x00})
	itxtData.WriteString(payloadText)

	if itxtData.Len() > MaxDfgITXtBytes {
		return nil, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
			fmt.Sprintf("iTXt chunk size %d exceeds %d byte limit", itxtData.Len(), MaxDfgITXtBytes), nil)
	}

	// Rebuild PNG chunks: copy all non-duplicate chunks, inject iTXt right before IEND
	var out bytes.Buffer
	out.Grow(len(pngBytes) + itxtData.Len() + 16)
	out.Write(pngMagic)

	offset := uint64(8)
	totalLen := uint64(len(pngBytes))
	chunkCount := 0
	injected := false

	for offset < totalLen {
		chunkCount++
		if chunkCount > MaxPngChunks {
			return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "too_many_png_chunks", "PNG chunk count exceeds 4096", nil)
		}
		remaining := totalLen - offset
		if remaining < 12 {
			return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "truncated_png_chunk", "truncated PNG chunk header", nil)
		}
		length := binary.BigEndian.Uint32(pngBytes[offset : offset+4])
		if uint64(length)+12 > remaining {
			return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "chunk_length_overflow", "PNG chunk length overflows input", nil)
		}
		chunkType := string(pngBytes[offset+4 : offset+8])
		dataStart := offset + 8
		dataEnd := dataStart + uint64(length)
		chunkEnd := dataEnd + 4

		// Strip any pre-existing DiagramForge-Scene iTXt chunk to guarantee uniqueness
		if chunkType == "iTXt" {
			if _, isDfg := parseDfgITXt(pngBytes[dataStart:dataEnd]); isDfg {
				offset = chunkEnd
				continue
			}
		}

		if chunkType == "IEND" && !injected {
			writePNGChunk(&out, "iTXt", itxtData.Bytes())
			injected = true
		}

		out.Write(pngBytes[offset:chunkEnd])
		offset = chunkEnd
		if chunkType == "IEND" {
			break
		}
	}

	if !injected {
		return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "truncated_png_chunk", "PNG missing IEND chunk", nil)
	}
	return out.Bytes(), nil
}

func writePNGChunk(w *bytes.Buffer, chunkType string, data []byte) {
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	w.Write(lenBuf[:])
	w.WriteString(chunkType)
	w.Write(data)

	crc := crc32.NewIEEE()
	_, _ = crc.Write([]byte(chunkType))
	_, _ = crc.Write(data)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	w.Write(crcBuf[:])
}

// ExtractDfgFromPNG safely scans PNG chunks and extracts the DiagramForge-Scene SceneDocument,
// defending against chunk overflow, >4096 chunks, duplicate chunks, CRC tampering, Zstd Window OOM bombs, and Deflate bombs.
func ExtractDfgFromPNG(pngBytes []byte) (*graph.SceneDocument, string, int64, error) {
	if len(pngBytes) < 8 || !bytes.Equal(pngBytes[:8], pngMagic) {
		return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_png_signature", "invalid PNG magic signature", nil)
	}

	offset := uint64(8)
	totalLen := uint64(len(pngBytes))
	var foundPayload []byte
	chunkCount := 0

	for offset < totalLen {
		chunkCount++
		if chunkCount > MaxPngChunks {
			return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "too_many_png_chunks",
				fmt.Sprintf("PNG chunk count exceeds max %d", MaxPngChunks), nil)
		}
		remaining := totalLen - offset
		if remaining < 12 {
			return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "truncated_png_chunk", "truncated PNG chunk", nil)
		}
		length := binary.BigEndian.Uint32(pngBytes[offset : offset+4])
		// Strict uint64 arithmetic prevents 32-bit wraparound/overflow attacks
		if uint64(length)+12 > remaining {
			return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "chunk_length_overflow", "PNG chunk length overflows remaining bytes", nil)
		}
		chunkType := string(pngBytes[offset+4 : offset+8])
		dataStart := offset + 8
		dataEnd := dataStart + uint64(length)
		crcStored := binary.BigEndian.Uint32(pngBytes[dataEnd : dataEnd+4])

		if chunkType == "iTXt" {
			if length > MaxDfgITXtBytes {
				return nil, "", 0, errImp(statusPayloadTooLarge, "DFG_IMP_PAYLOAD_TOO_LARGE", "raw_size_exceeded",
					fmt.Sprintf("PNG iTXt chunk length %d exceeds %d limit", length, MaxDfgITXtBytes),
					map[string]any{"limitBytes": MaxDfgITXtBytes})
			}
			if crc32.ChecksumIEEE(pngBytes[offset+4:dataEnd]) != crcStored {
				return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_CORRUPT_CHECKSUM", "crc32_mismatch", "PNG iTXt CRC-32 checksum mismatch", nil)
			}
			if payload, isDfg := parseDfgITXt(pngBytes[dataStart:dataEnd]); isDfg {
				if foundPayload != nil {
					return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "duplicate_dfg_chunk",
						"duplicate DiagramForge-Scene iTXt chunks are forbidden", nil)
				}
				foundPayload = payload
			}
		}

		offset = dataEnd + 4
		if chunkType == "IEND" {
			break
		}
	}

	if foundPayload == nil {
		return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "missing_dfg_chunk",
			"PNG does not contain a DiagramForge-Scene chunk", nil)
	}

	var (
		jsonBytes []byte
		encoding  string
	)
	switch {
	case bytes.HasPrefix(foundPayload, []byte("DFG1:")):
		encoding = "DFG1"
		rawZstd, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(foundPayload[5:])))
		if err != nil {
			return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_base64", "invalid base64 in DFG1 payload", nil)
		}
		var unpackErr error
		jsonBytes, unpackErr = decompressDFG1Zstd(rawZstd)
		if unpackErr != nil {
			return nil, "", 0, unpackErr
		}

	case bytes.HasPrefix(foundPayload, []byte("DFG2:")):
		encoding = "DFG2"
		rawDeflate, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(foundPayload[5:])))
		if err != nil {
			return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_base64", "invalid base64 in DFG2 payload", nil)
		}
		var unpackErr error
		jsonBytes, unpackErr = decompressDFG2Deflate(rawDeflate)
		if unpackErr != nil {
			return nil, "", 0, unpackErr
		}

	default:
		return nil, "", 0, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "unsupported_dfg_encoding",
			"unsupported DiagramForge-Scene payload prefix (expected DFG1: or DFG2:)", nil)
	}

	doc, err := verifyAndDecodeCanonicalDFG(jsonBytes)
	if err != nil {
		return nil, "", 0, err
	}
	return doc, encoding, int64(len(jsonBytes)), nil
}

func decompressDFG1Zstd(rawZstd []byte) ([]byte, error) {
	// Enforce strict Zstd window (8 MiB), memory (24 MiB), and single concurrency to defeat 128MB+ window OOM bombs.
	zr, err := zstd.NewReader(bytes.NewReader(rawZstd),
		zstd.WithDecoderMaxWindow(8<<20),
		zstd.WithDecoderMaxMemory(24<<20),
		zstd.WithDecoderConcurrency(1),
	)
	if err != nil {
		return nil, errImp(statusBadRequest, "DFG_IMP_ZSTD_BOMB", "zstd_window_exceeded", "zstd decoder init rejected: "+err.Error(), nil)
	}
	defer zr.Close()

	data, err := io.ReadAll(io.LimitReader(zr, MaxDfgUnpackedJSON+1))
	if err != nil {
		low := strings.ToLower(err.Error())
		if strings.Contains(low, "window") || strings.Contains(low, "memory") || strings.Contains(low, "limit") {
			return nil, errImp(statusBadRequest, "DFG_IMP_ZSTD_BOMB", "zstd_window_exceeded",
				"zstd frame window or memory limit exceeded: "+err.Error(),
				map[string]any{"maxWindowBytes": 8 << 20})
		}
		return nil, errImp(statusBadRequest, "DFG_IMP_CORRUPT_CHECKSUM", "corrupt_zstd", "corrupt zstd stream: "+err.Error(), nil)
	}
	if int64(len(data)) > MaxDfgUnpackedJSON {
		return nil, errImp(statusBadRequest, "DFG_IMP_ZSTD_BOMB", "zstd_limit_exceeded",
			fmt.Sprintf("zstd unpacked payload exceeds %d byte safety limit", MaxDfgUnpackedJSON),
			map[string]any{"limitBytes": MaxDfgUnpackedJSON})
	}
	return data, nil
}

func decompressDFG2Deflate(rawDeflate []byte) ([]byte, error) {
	cr := &countingByteReader{r: bytes.NewReader(rawDeflate)}
	fr := flate.NewReader(cr)
	defer fr.Close()

	// 64 KiB slab reading + 100:1 expansion ratio circuit breaker defends DFG2 against Deflate Bombs.
	data, err := readLimitedSlabs(io.LimitReader(fr, MaxDfgUnpackedJSON+1), MaxDfgUnpackedJSON, cr)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func parseDfgITXt(data []byte) ([]byte, bool) {
	// Format: Keyword \0 CompressionFlag CompressionMethod LanguageTag \0 TranslatedKeyword \0 Text
	nul1 := bytes.IndexByte(data, 0)
	if nul1 < 0 || !bytes.Equal(data[:nul1], dfgITXtKeyword) {
		return nil, false
	}
	pos := nul1 + 1
	if pos+2 > len(data) {
		return nil, true
	}
	// Skip CompressionFlag and CompressionMethod (both 0x00)
	pos += 2
	nul2 := bytes.IndexByte(data[pos:], 0)
	if nul2 < 0 {
		return nil, true
	}
	pos += nul2 + 1
	nul3 := bytes.IndexByte(data[pos:], 0)
	if nul3 < 0 {
		return nil, true
	}
	pos += nul3 + 1
	return data[pos:], true
}

func verifyAndDecodeCanonicalDFG(jsonBytes []byte) (*graph.SceneDocument, error) {
	var rawEnv rawDFGEnvelope
	if err := json.Unmarshal(jsonBytes, &rawEnv); err != nil {
		return nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error", "malformed DFG JSON envelope: "+err.Error(), nil)
	}
	trimmedDoc := bytes.TrimSpace(rawEnv.Document)
	if rawEnv.Magic != "diagramforge.scene" || len(trimmedDoc) == 0 || bytes.Equal(trimmedDoc, []byte("null")) {
		return nil, errImp(statusBadRequest, "DFG_IMP_INVALID_ARCHIVE", "invalid_dfg_envelope", "invalid DiagramForge scene magic or missing document", nil)
	}

	// Enforce non-empty SHA-256 checksum (reject blank checksum bypass attempts)
	checksum := strings.TrimSpace(rawEnv.ChecksumSHA256)
	if checksum == "" {
		return nil, errImp(statusBadRequest, "DFG_IMP_CORRUPT_CHECKSUM", "missing_sha256_checksum",
			"DFG scene payload missing required SHA-256 checksum", nil)
	}

	// Verify SHA-256 directly over the raw embedded document JSON bytes BEFORE unmarshaling
	// so nested struct/map key-ordering differences can never cause false sha256_mismatch.
	sum := sha256.Sum256(trimmedDoc)
	expectedHex := hex.EncodeToString(sum[:])
	if !strings.EqualFold(checksum, expectedHex) {
		return nil, errImp(statusBadRequest, "DFG_IMP_CORRUPT_CHECKSUM", "sha256_mismatch",
			"DFG scene payload SHA-256 checksum mismatch", nil)
	}

	var doc graph.SceneDocument
	if err := json.Unmarshal(trimmedDoc, &doc); err != nil {
		return nil, errImp(statusBadRequest, "DFG_IMP_SYNTAX_ERROR", "parse_syntax_error", "malformed DFG scene document: "+err.Error(), nil)
	}
	if len(doc.Elements) > MaxSceneElements {
		return nil, errImp(statusBadRequest, "DFG_IMP_ELEMENT_LIMIT", "element_count_exceeded",
			fmt.Sprintf("DFG scene contains %d elements (max %d)", len(doc.Elements), MaxSceneElements), nil)
	}
	return &doc, nil
}
