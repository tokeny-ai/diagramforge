package codec

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

const (
	maxActiveParsedFonts = 2
	defaultFontIdleTTL   = 5 * time.Minute
	maxSubsetCacheItems  = 64
	maxSubsetCacheBytes  = 16 << 20 // 16 MiB
)

type fontRecord struct {
	Info       FontDescriptorInfo
	SHA256     string
	SupportsCJK bool
	FileSize   int64
}

type activeFontEntry struct {
	fontID   string
	rawBytes []byte
	parsed   *sfnt.Font
	lastUsed time.Time
}

type subsetCacheItem struct {
	key   string
	bytes []byte
}

// FontRegistry manages Tier 1 (system), Tier 2 (./data/fonts), and Tier 3 (builtin Latin)
// TrueType-only fonts with strict magic + glyf/loca validation, <=2 active font cache,
// 5m idle raw-byte eviction, and 64-entry/16MB subset LRU cache.
type FontRegistry struct {
	mu              sync.Mutex
	fontsByID       map[string]*fontRecord
	activeFormalID  string
	activeSketchID  string
	builtinLatinID  string
	cjkReady        bool
	skippedCffFonts []SkippedFontInfo
	diagnostics     []CodecDiagnostic

	// FontParseCache: max 2 active fonts with raw bytes evicted after 5m idle.
	activeFonts   []*activeFontEntry
	builtinRaw    []byte
	builtinParsed *sfnt.Font
	nowFunc       func() time.Time
	idleTTL       time.Duration

	// FontSubsetCache: LRU <= 64 entries & <= 16 MiB.
	subsetLRU   *list.List
	subsetMap   map[string]*list.Element
	subsetBytes int

	subsetHits   int64
	subsetMisses int64
}

func (r *FontRegistry) now() time.Time {
	if r.nowFunc != nil {
		return r.nowFunc()
	}
	return time.Now()
}

func (r *FontRegistry) ttl() time.Duration {
	if r.idleTTL > 0 {
		return r.idleTTL
	}
	return defaultFontIdleTTL
}

// NewFontRegistry scans configured directories (and OS system dirs unless disabled),
// strictly accepting only TrueType (0x00010000 / 'true' + glyf + loca) fonts,
// prioritizing static .ttf over variable fonts (fvar/gvar), and recording any CFF (.otf / 'OTTO')
// fonts in SkippedCffFonts.
func NewFontRegistry(extraDirs []string, disableSystemFonts bool) *FontRegistry {
	reg := &FontRegistry{
		fontsByID: make(map[string]*fontRecord),
		subsetLRU: list.New(),
		subsetMap: make(map[string]*list.Element),
		nowFunc:   time.Now,
		idleTTL:   defaultFontIdleTTL,
	}

	// Register Tier 3 built-in minimal TrueType Latin fallback (parsed once and cached)
	reg.builtinRaw = buildBuiltinMinimalLatinTTF()
	reg.builtinParsed, _ = safeSFNTParse(reg.builtinRaw)
	builtinSum := sha256.Sum256(reg.builtinRaw)
	reg.builtinLatinID = "latin_builtin"
	reg.fontsByID[reg.builtinLatinID] = &fontRecord{
		Info: FontDescriptorInfo{
			FontID:  reg.builtinLatinID,
			Tier:    "builtin_latin",
			Outline: "truetype_glyf",
			License: "SIL OFL 1.1",
		},
		SHA256:      hex.EncodeToString(builtinSum[:]),
		SupportsCJK: false,
		FileSize:    int64(len(reg.builtinRaw)),
	}

	// Scan Tier 2 (data_fonts) first, then Tier 1 (system)
	type scanDir struct {
		path string
		tier string
	}
	var dirs []scanDir
	for _, d := range extraDirs {
		if strings.TrimSpace(d) != "" {
			dirs = append(dirs, scanDir{path: d, tier: "data_fonts"})
		}
	}
	if envDir := strings.TrimSpace(os.Getenv("DFG_FONT_DIR")); envDir != "" {
		dirs = append(dirs, scanDir{path: envDir, tier: "data_fonts"})
	}
	dirs = append(dirs, scanDir{path: filepath.Join(".", "data", "fonts"), tier: "data_fonts"})

	if !disableSystemFonts {
		for _, sd := range osSystemFontDirs() {
			dirs = append(dirs, scanDir{path: sd, tier: "system"})
		}
	}

	// Candidate whitelist priorities (static .ttf strictly preferred over variable fonts)
	formalPriority := []string{
		"notosanssc-regular.ttf",
		"wqy-microhei.ttf",
		"droidsansfallbackfull.ttf",
		"simhei.ttf",
		"deng.ttf",
		"stxihei.ttf",
		"simsunb.ttf",
		"stsong.ttf",
		"notosanssc-vf.ttf",
	}
	sketchPriority := []string{
		"lxgwwenkai-regular.ttf",
		"stkaiti.ttf",
		"simkai.ttf",
		"simfang.ttf",
	}

	type fontCandidate struct {
		name       string
		lowName    string
		fullPath   string
		tier       string
		fileSize   int64
		isVariable bool
		fRank      int
		sRank      int
		effFRank   int
		effSRank   int
	}

	var candidates []fontCandidate
	var skippedVFFiles []string
	seenPaths := make(map[string]bool)

	for _, sd := range dirs {
		entries, err := os.ReadDir(sd.path)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			lowName := strings.ToLower(name)
			extName := filepath.Ext(lowName)
			if extName != ".ttf" && extName != ".otf" {
				continue
			}
			fullPath := filepath.Join(sd.path, name)
			if seenPaths[fullPath] {
				continue
			}
			seenPaths[fullPath] = true

			// Check priority eligibility for system dirs (avoid reading 300 unrelated Windows fonts)
			fRank := matchPriority(lowName, formalPriority)
			sRank := matchPriority(lowName, sketchPriority)
			if sd.tier == "system" && extName == ".ttf" && fRank < 0 && sRank < 0 {
				continue
			}

			fi, err := ent.Info()
			if err != nil || fi.Size() <= 12 || fi.Size() > MaxFontFileBytes {
				continue
			}

			// Fast header + SFNT table directory validation (microseconds, zero full file read)
			okTTF, isVariable, skipReason := validateTrueTypeHeaderFile(fullPath)
			if !okTTF {
				if skipReason != "" {
					reg.skippedCffFonts = append(reg.skippedCffFonts, SkippedFontInfo{
						FileName: name,
						Tier:     sd.tier,
						Reason:   skipReason,
					})
				}
				continue
			}

			tierBias := 0
			if sd.tier == "system" {
				tierBias = 100
			}
			vfPenalty := 0
			if isVariable {
				vfPenalty = 1000
				skippedVFFiles = append(skippedVFFiles, name)
			}
			effFRank := fRank
			if effFRank < 0 {
				effFRank = 50
			}
			effFRank += tierBias + vfPenalty

			effSRank := 9999
			if sRank >= 0 {
				effSRank = sRank + tierBias + vfPenalty
			}

			candidates = append(candidates, fontCandidate{
				name:       name,
				lowName:    lowName,
				fullPath:   fullPath,
				tier:       sd.tier,
				fileSize:   fi.Size(),
				isVariable: isVariable,
				fRank:      fRank,
				sRank:      sRank,
				effFRank:   effFRank,
				effSRank:   effSRank,
			})
		}
	}

	// Sort candidates so static fonts (vfPenalty=0) and data_fonts are evaluated BEFORE system/VF fonts.
	// This avoids full disk reads of lower-priority system fonts on cold start once winners are found.
	sort.SliceStable(candidates, func(i, j int) bool {
		minI := min(candidates[i].effFRank, candidates[i].effSRank)
		minJ := min(candidates[j].effFRank, candidates[j].effSRank)
		if minI != minJ {
			return minI < minJ
		}
		return candidates[i].lowName < candidates[j].lowName
	})

	bestFormalRank := 9999
	bestSketchRank := 9999

	for _, cand := range candidates {
		// For system fonts, skip full file I/O if this candidate cannot beat already-confirmed winners
		if cand.tier == "system" && cand.effFRank >= bestFormalRank && cand.effSRank >= bestSketchRank {
			continue
		}

		raw, err := os.ReadFile(cand.fullPath)
		if err != nil {
			continue
		}
		parsed, err := safeSFNTParse(raw)
		if err != nil {
			reg.skippedCffFonts = append(reg.skippedCffFonts, SkippedFontInfo{
				FileName: cand.name,
				Tier:     cand.tier,
				Reason:   "sfnt_parse_failed",
			})
			continue
		}

		supportsCJK := fontSupportsCJK(parsed)
		if !supportsCJK && cand.tier == "system" {
			continue
		}

		sum := sha256.Sum256(raw)
		fontID := deriveFontID(cand.lowName, cand.tier)
		license := "System Installed (Read-Only)"
		if cand.tier == "data_fonts" {
			license = "SIL OFL 1.1"
		}
		rec := &fontRecord{
			Info: FontDescriptorInfo{
				FontID:     fontID,
				Tier:       cand.tier,
				Outline:    "truetype_glyf",
				License:    license,
				Path:       cand.fullPath,
				IsVariable: cand.isVariable,
			},
			SHA256:      hex.EncodeToString(sum[:]),
			SupportsCJK: supportsCJK,
			FileSize:    cand.fileSize,
		}
		reg.fontsByID[fontID] = rec

		if supportsCJK {
			reg.cjkReady = true
			if cand.effFRank < bestFormalRank {
				bestFormalRank = cand.effFRank
				reg.activeFormalID = fontID
			}
			if cand.sRank >= 0 && cand.effSRank < bestSketchRank {
				bestSketchRank = cand.effSRank
				reg.activeSketchID = fontID
			}
		}
	}

	if reg.activeSketchID == "" {
		reg.activeSketchID = reg.activeFormalID
	}

	// Emit diagnostic when falling back to a variable font (fvar/gvar) or deprioritizing VF behind static .ttf
	if rec := reg.fontsByID[reg.activeFormalID]; rec != nil && rec.Info.IsVariable {
		reg.diagnostics = append(reg.diagnostics, CodecDiagnostic{
			Level:   "warn",
			Code:    "DFG_FONT_VF_FALLBACK",
			Message: fmt.Sprintf("no static TrueType CJK font found; falling back to variable font %s (%s)", rec.Info.FontID, filepath.Base(rec.Info.Path)),
		})
	} else if len(skippedVFFiles) > 0 && reg.activeFormalID != "" {
		reg.diagnostics = append(reg.diagnostics, CodecDiagnostic{
			Level:   "info",
			Code:    "DFG_FONT_VF_DEPRIORITIZED",
			Message: fmt.Sprintf("preferred static TrueType font %s over variable font(s): %s", reg.activeFormalID, strings.Join(skippedVFFiles, ", ")),
		})
	}

	return reg
}

func osSystemFontDirs() []string {
	switch runtime.GOOS {
	case "windows":
		return []string{`C:\Windows\Fonts`}
	case "darwin":
		return []string{"/System/Library/Fonts", "/Library/Fonts"}
	default:
		home, _ := os.UserHomeDir()
		dirs := []string{"/usr/share/fonts", "/usr/local/share/fonts"}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "share", "fonts"))
		}
		return dirs
	}
}

func matchPriority(lowName string, list []string) int {
	for i, item := range list {
		if lowName == item {
			return i
		}
	}
	return -1
}

func deriveFontID(lowName, tier string) string {
	switch {
	case strings.Contains(lowName, "notosanssc"):
		return "noto_sans_sc"
	case strings.Contains(lowName, "lxgwwenkai"):
		return "lxgw_wenkai"
	case strings.Contains(lowName, "wqy"):
		return "wqy_microhei"
	case strings.Contains(lowName, "simhei"):
		return "system_simhei"
	case strings.Contains(lowName, "simkai") || strings.Contains(lowName, "stkaiti"):
		return "system_kaiti"
	default:
		base := strings.TrimSuffix(lowName, filepath.Ext(lowName))
		return tier + "_" + normalizeFieldKey(base)
	}
}

// validateTrueTypeHeaderFile strictly checks SFNT magic (0x00010000 or 'true'),
// verifies presence of both 'glyf' and 'loca' tables, and detects variable fonts ('fvar'/'gvar').
// CFF ('OTTO') is immediately rejected.
func validateTrueTypeHeaderFile(path string) (bool, bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return false, false, ""
	}
	defer f.Close()

	var hdr [12]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		return false, false, ""
	}
	magic := binary.BigEndian.Uint32(hdr[0:4])
	switch magic {
	case 0x4F54544F: // 'OTTO' CFF OpenType
		return false, false, "cff_outline_unsupported"
	case 0x74746366: // 'ttcf' TrueType Collection
		return false, false, "ttc_collection_unsupported"
	case 0x00010000, 0x74727565: // TrueType or Apple 'true'
		// valid TrueType sfntVersion
	default:
		return false, false, "unknown_sfnt_magic"
	}

	numTables := int(binary.BigEndian.Uint16(hdr[4:6]))
	if numTables == 0 || numTables > 256 {
		return false, false, "invalid_table_count"
	}
	dirBuf := make([]byte, numTables*16)
	if _, err := f.ReadAt(dirBuf, 12); err != nil {
		return false, false, "truncated_table_directory"
	}

	hasGlyf, hasLoca, hasCmap, hasHmtx := false, false, false, false
	isVariable := false
	for i := 0; i < numTables; i++ {
		tag := string(dirBuf[i*16 : i*16+4])
		switch tag {
		case "glyf":
			hasGlyf = true
		case "loca":
			hasLoca = true
		case "cmap":
			hasCmap = true
		case "hmtx":
			hasHmtx = true
		case "fvar", "gvar":
			isVariable = true
		}
	}
	if !hasGlyf || !hasLoca {
		return false, false, "cff_outline_unsupported"
	}
	if !hasCmap || !hasHmtx {
		return false, false, "missing_required_tables"
	}
	return true, isVariable, ""
}

func safeSFNTParse(raw []byte) (f *sfnt.Font, err error) {
	defer func() {
		if r := recover(); r != nil {
			f = nil
			err = fmt.Errorf("sfnt parse panic: %v", r)
		}
	}()
	return sfnt.Parse(raw)
}

func fontSupportsCJK(f *sfnt.Font) bool {
	var buf sfnt.Buffer
	probes := []rune{'中', '文', '订', '单'}
	hits := 0
	for _, r := range probes {
		gid, err := f.GlyphIndex(&buf, r)
		if err == nil && gid != 0 {
			hits++
		}
	}
	return hits >= 3
}

// Status returns the FontRegistryStatus matching GET /api/v1/export/fonts/status.
func (r *FontRegistry) Status() FontRegistryStatus {
	r.mu.Lock()
	defer r.mu.Unlock()

	st := FontRegistryStatus{
		CJKReady:        r.cjkReady,
		SkippedCffFonts: append([]SkippedFontInfo(nil), r.skippedCffFonts...),
		Diagnostics:     append([]CodecDiagnostic(nil), r.diagnostics...),
		RecommendedDownloads: []RecommendedFontDownload{
			{Name: "Noto Sans SC (思源黑体 TrueType .ttf)", License: "SIL OFL 1.1", TargetDir: "./data/fonts/"},
			{Name: "LXGW WenKai (霞鹜文楷 TrueType .ttf)", License: "SIL OFL 1.1", TargetDir: "./data/fonts/"},
		},
	}
	if rec := r.fontsByID[r.activeFormalID]; rec != nil {
		cp := rec.Info
		st.ActiveFormalFont = &cp
	}
	if rec := r.fontsByID[r.activeSketchID]; rec != nil {
		cp := rec.Info
		st.ActiveSketchFont = &cp
	}
	return st
}

// ActiveCacheCount returns the number of currently resident parsed font raw buffers (<= 2).
func (r *FontRegistry) ActiveCacheCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.activeFonts)
}

// SubsetCacheStats returns (items, totalBytes, hits, misses).
func (r *FontRegistry) SubsetCacheStats() (int, int, int64, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.subsetLRU.Len(), r.subsetBytes, r.subsetHits, r.subsetMisses
}

// EvictIdleRawBytes releases non-builtin raw TTF byte buffers idle longer than idleTTL (5m default) as of now.
func (r *FontRegistry) EvictIdleRawBytes(now time.Time) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.evictIdleRawBytesLocked(now, r.ttl())
}

func (r *FontRegistry) evictIdleRawBytesLocked(now time.Time, maxIdle time.Duration) int {
	kept := r.activeFonts[:0]
	evicted := 0
	for _, e := range r.activeFonts {
		if now.Sub(e.lastUsed) >= maxIdle {
			e.rawBytes = nil
			e.parsed = nil
			evicted++
			continue
		}
		kept = append(kept, e)
	}
	r.activeFonts = kept
	return evicted
}

// AcquireActiveTrueType loads or retrieves a parsed TrueType font from the <=2 slot FontParseCache,
// performing lazy idle raw-byte eviction on every entry.
func (r *FontRegistry) AcquireActiveTrueType(fontID string) (*fontRecord, []byte, *sfnt.Font, error) {
	now := r.now()
	r.mu.Lock()
	r.evictIdleRawBytesLocked(now, r.ttl())

	rec, ok := r.fontsByID[fontID]
	if !ok {
		r.mu.Unlock()
		return nil, nil, nil, fmt.Errorf("font %q not found", fontID)
	}
	if fontID == r.builtinLatinID {
		raw := r.builtinRaw
		parsed := r.builtinParsed
		r.mu.Unlock()
		if parsed == nil {
			var err error
			parsed, err = safeSFNTParse(raw)
			if err != nil {
				return rec, raw, nil, err
			}
			r.mu.Lock()
			r.builtinParsed = parsed
			r.mu.Unlock()
		}
		return rec, raw, parsed, nil
	}
	for _, e := range r.activeFonts {
		if e.fontID == fontID && len(e.rawBytes) > 0 && e.parsed != nil {
			e.lastUsed = now
			raw, parsed := e.rawBytes, e.parsed
			r.mu.Unlock()
			return rec, raw, parsed, nil
		}
	}
	path := rec.Info.Path
	r.mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	parsed, err := safeSFNTParse(raw)
	if err != nil {
		return nil, nil, nil, err
	}

	nowAfter := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.evictIdleRawBytesLocked(nowAfter, r.ttl())

	// Check if another goroutine populated it concurrently
	for _, e := range r.activeFonts {
		if e.fontID == fontID {
			e.rawBytes = raw
			e.parsed = parsed
			e.lastUsed = nowAfter
			return rec, raw, parsed, nil
		}
	}
	// Evict oldest entry if at maxActiveParsedFonts (2)
	if len(r.activeFonts) >= maxActiveParsedFonts {
		oldestIdx := 0
		for i := 1; i < len(r.activeFonts); i++ {
			if r.activeFonts[i].lastUsed.Before(r.activeFonts[oldestIdx].lastUsed) {
				oldestIdx = i
			}
		}
		r.activeFonts[oldestIdx].rawBytes = nil
		r.activeFonts[oldestIdx].parsed = nil
		r.activeFonts = append(r.activeFonts[:oldestIdx], r.activeFonts[oldestIdx+1:]...)
	}
	r.activeFonts = append(r.activeFonts, &activeFontEntry{
		fontID:   fontID,
		rawBytes: raw,
		parsed:   parsed,
		lastUsed: nowAfter,
	})
	return rec, raw, parsed, nil
}

// SelectFontForRole resolves the appropriate fontID for formal/sketch + CJK policy.
func (r *FontRegistry) SelectFontForRole(role string, needsCJK bool, strictCJK bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if needsCJK {
		if !r.cjkReady {
			if strictCJK {
				return "", errExp(statusUnprocessableEntity, "DFG_EXP_CJK_FONT_MISSING", "no_cjk_font_installed",
					"no TrueType (.ttf) CJK font installed in system or ./data/fonts/ (CFF .otf fonts are unsupported)",
					map[string]any{"skippedCffCount": len(r.skippedCffFonts)})
			}
			return r.builtinLatinID, nil
		}
		if role == "sketch" && r.activeSketchID != "" {
			return r.activeSketchID, nil
		}
		return r.activeFormalID, nil
	}

	// Pure Latin/ASCII: prefer formal/sketch font if available for crisp typography, else builtin Latin
	if role == "sketch" && r.activeSketchID != "" {
		return r.activeSketchID, nil
	}
	if r.activeFormalID != "" {
		return r.activeFormalID, nil
	}
	return r.builtinLatinID, nil
}

// BuildFontSubset dynamically generates a minimal standards-compliant TrueType (.ttf) subset
// containing only the requested BMP runes (+ mandatory space/fallback/ASCII punctuation),
// cached in the thread-safe 64-entry / 16MB LRU FontSubsetCache.
func (r *FontRegistry) BuildFontSubset(ctx context.Context, fontID string, usedRunes []rune) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, errExp(statusGatewayTimeout, "DFG_EXP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}
	r.EvictIdleRawBytes(r.now())

	sortedRunes := normalizeAndMapNonBMPFallback(usedRunes)

	r.mu.Lock()
	rec, ok := r.fontsByID[fontID]
	isBuiltin := fontID == r.builtinLatinID
	builtinRaw := r.builtinRaw
	r.mu.Unlock()
	if !ok {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error", fmt.Sprintf("font %q not found", fontID), nil)
	}

	// If builtin Latin font is already tiny (< 16KB), return it directly
	if isBuiltin {
		return builtinRaw, nil
	}

	cacheKey := hashSubsetKey(rec.SHA256, sortedRunes)
	if cached, hit := r.getSubsetCache(cacheKey); hit {
		return cached, nil
	}

	_, rawBytes, parsed, err := r.AcquireActiveTrueType(fontID)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error", err.Error(), nil)
	}

	subsetBytes, err := assembleSubsetTTF(rawBytes, parsed, sortedRunes, cacheKey)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error", err.Error(), nil)
	}

	r.putSubsetCache(cacheKey, subsetBytes)
	return subsetBytes, nil
}

func (r *FontRegistry) getSubsetCache(key string) ([]byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if elem, ok := r.subsetMap[key]; ok {
		r.subsetLRU.MoveToFront(elem)
		r.subsetHits++
		return elem.Value.(*subsetCacheItem).bytes, true
	}
	r.subsetMisses++
	return nil, false
}

func (r *FontRegistry) putSubsetCache(key string, data []byte) {
	if len(data) > maxSubsetCacheBytes {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if elem, ok := r.subsetMap[key]; ok {
		old := elem.Value.(*subsetCacheItem)
		r.subsetBytes -= len(old.bytes)
		old.bytes = data
		r.subsetBytes += len(data)
		r.subsetLRU.MoveToFront(elem)
		return
	}
	item := &subsetCacheItem{key: key, bytes: data}
	elem := r.subsetLRU.PushFront(item)
	r.subsetMap[key] = elem
	r.subsetBytes += len(data)

	for r.subsetLRU.Len() > maxSubsetCacheItems || r.subsetBytes > maxSubsetCacheBytes {
		back := r.subsetLRU.Back()
		if back == nil {
			break
		}
		ev := back.Value.(*subsetCacheItem)
		delete(r.subsetMap, ev.key)
		r.subsetBytes -= len(ev.bytes)
		r.subsetLRU.Remove(back)
	}
}

func normalizeAndMapNonBMPFallback(in []rune) []rune {
	set := map[rune]struct{}{
		' ':    {},
		'□':    {}, // U+25A1 fallback box for non-BMP or missing glyphs
		'…':    {}, // U+2026 ellipsis for clipped lines
		'-':    {},
		'.':    {},
		',':    {},
		':':    {},
		'(':    {},
		')':    {},
		'[':    {},
		']':    {},
		'/':    {},
		'_':    {},
	}
	for _, r := range in {
		if r == 0 || r == '\n' || r == '\r' || r == '\t' {
			continue
		}
		if r > 0xFFFF {
			// v1 BMP policy: non-BMP maps to U+25A1 fallback
			set['□'] = struct{}{}
			continue
		}
		set[r] = struct{}{}
	}
	out := make([]rune, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func hashSubsetKey(fontSHA string, sortedRunes []rune) string {
	h := sha256.New()
	_, _ = h.Write([]byte(fontSHA))
	_, _ = h.Write([]byte{'|'})
	var buf [4]byte
	for _, r := range sortedRunes {
		binary.BigEndian.PutUint32(buf[:], uint32(r))
		_, _ = h.Write(buf[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func containsCJK(runes []rune) bool {
	for _, r := range runes {
		if unicode.Is(unicode.Han, r) ||
			unicode.Is(unicode.Hiragana, r) ||
			unicode.Is(unicode.Katakana, r) ||
			unicode.Is(unicode.Hangul, r) ||
			(r >= 0x3000 && r <= 0x303F) ||
			(r >= 0xFF00 && r <= 0xFFEF) {
			return true
		}
	}
	return false
}

// ---- Pure-Go TrueType Binary Subsetter (glyf + loca + cmap Format 4 + composite closure) ----

type sfntTableSlice struct {
	tag  string
	data []byte
}

func parseSFNTTables(raw []byte) (map[string][]byte, error) {
	if len(raw) < 12 {
		return nil, errors.New("font too short")
	}
	numTables := int(binary.BigEndian.Uint16(raw[4:6]))
	if len(raw) < 12+numTables*16 {
		return nil, errors.New("truncated table directory")
	}
	tables := make(map[string][]byte, numTables)
	for i := 0; i < numTables; i++ {
		off := 12 + i*16
		tag := string(raw[off : off+4])
		tOff := binary.BigEndian.Uint32(raw[off+8 : off+12])
		tLen := binary.BigEndian.Uint32(raw[off+12 : off+16])
		if uint64(tOff)+uint64(tLen) > uint64(len(raw)) {
			return nil, fmt.Errorf("table %s out of bounds", tag)
		}
		tables[tag] = raw[tOff : tOff+tLen]
	}
	return tables, nil
}

func assembleSubsetTTF(rawBytes []byte, parsed *sfnt.Font, sortedRunes []rune, subsetSeed string) ([]byte, error) {
	tables, err := parseSFNTTables(rawBytes)
	if err != nil {
		return nil, err
	}
	headTbl := tables["head"]
	hheaTbl := tables["hhea"]
	maxpTbl := tables["maxp"]
	hmtxTbl := tables["hmtx"]
	locaTbl := tables["loca"]
	glyfTbl := tables["glyf"]
	if len(headTbl) < 54 || len(hheaTbl) < 36 || len(maxpTbl) < 6 || len(hmtxTbl) < 4 || len(locaTbl) < 4 || glyfTbl == nil {
		return nil, errors.New("missing required TrueType tables")
	}

	// Decide atomically whether to retain or drop all TrueType hinting tables (cvt / fpgm / prep).
	// Partial retention breaks fpgm function calls and cvt indices in PDF/OS TrueType interpreters.
	const maxHintTableBytes = 16384
	hintTags := []string{"cvt ", "fpgm", "prep"}
	hasAnyHintTable := false
	keepHinting := true
	for _, ht := range hintTags {
		if td, ok := tables[ht]; ok && len(td) > 0 {
			hasAnyHintTable = true
			if len(td) > maxHintTableBytes {
				keepHinting = false
			}
		}
	}
	if !hasAnyHintTable {
		keepHinting = false
	}

	indexToLocFormat := int16(binary.BigEndian.Uint16(headTbl[50:52]))
	origNumGlyphs := int(binary.BigEndian.Uint16(maxpTbl[4:6]))
	origNumHMetrics := int(binary.BigEndian.Uint16(hheaTbl[34:36]))

	// Helper to locate a glyph slice in orig glyf table
	getGlyphSpan := func(gid int) (uint32, uint32, error) {
		if gid < 0 || gid >= origNumGlyphs {
			return 0, 0, fmt.Errorf("gid %d out of range %d", gid, origNumGlyphs)
		}
		var startOff, endOff uint32
		if indexToLocFormat == 0 {
			if (gid+2)*2 > len(locaTbl) {
				return 0, 0, errors.New("short loca out of bounds")
			}
			startOff = uint32(binary.BigEndian.Uint16(locaTbl[gid*2:gid*2+2])) * 2
			endOff = uint32(binary.BigEndian.Uint16(locaTbl[(gid+1)*2:(gid+1)*2+2])) * 2
		} else {
			if (gid+2)*4 > len(locaTbl) {
				return 0, 0, errors.New("long loca out of bounds")
			}
			startOff = binary.BigEndian.Uint32(locaTbl[gid*4 : gid*4+4])
			endOff = binary.BigEndian.Uint32(locaTbl[(gid+1)*4 : (gid+1)*4+4])
		}
		if endOff < startOff || uint64(endOff) > uint64(len(glyfTbl)) {
			return 0, 0, errors.New("glyf span out of bounds")
		}
		return startOff, endOff, nil
	}

	// 1. Map BMP runes -> original GIDs using sfnt.Font
	glyphSet := map[int]struct{}{0: {}} // always retain .notdef (GID 0)
	runeToOldGID := make(map[rune]int, len(sortedRunes))
	var sbuf sfnt.Buffer
	for _, ch := range sortedRunes {
		gid, err := parsed.GlyphIndex(&sbuf, ch)
		if err == nil && gid != 0 && int(gid) < origNumGlyphs {
			runeToOldGID[ch] = int(gid)
			glyphSet[int(gid)] = struct{}{}
		}
	}

	// 2. Recursive composite glyph closure (prevent missing strokes in composite CJK/accented glyphs)
	queue := make([]int, 0, len(glyphSet))
	for g := range glyphSet {
		queue = append(queue, g)
	}
	for len(queue) > 0 {
		g := queue[0]
		queue = queue[1:]
		sOff, eOff, err := getGlyphSpan(g)
		if err != nil || eOff-sOff < 10 {
			continue
		}
		gBytes := glyfTbl[sOff:eOff]
		numContours := int16(binary.BigEndian.Uint16(gBytes[0:2]))
		if numContours >= 0 {
			continue
		}
		for _, compGID := range extractCompositeComponentGIDs(gBytes) {
			if compGID >= 0 && compGID < origNumGlyphs {
				if _, exists := glyphSet[compGID]; !exists {
					glyphSet[compGID] = struct{}{}
					queue = append(queue, compGID)
				}
			}
		}
	}

	// 3. Assign compact new GIDs 0..K-1 (preserving GID 0 = .notdef)
	oldGIDs := make([]int, 0, len(glyphSet))
	for g := range glyphSet {
		oldGIDs = append(oldGIDs, g)
	}
	sort.Ints(oldGIDs)
	oldToNew := make(map[int]uint16, len(oldGIDs))
	for newID, oldID := range oldGIDs {
		oldToNew[oldID] = uint16(newID)
	}
	newNumGlyphs := len(oldGIDs)
	if newNumGlyphs > 65535 {
		return nil, fmt.Errorf("subset glyph count %d exceeds uint16 max 65535", newNumGlyphs)
	}

	// 4. Build new glyf + 32-bit loca + hmtx
	var newGlyf bytes.Buffer
	newLoca := make([]byte, (newNumGlyphs+1)*4)
	newHmtx := make([]byte, newNumGlyphs*4)

	lastAdv := uint16(0)
	if origNumHMetrics > 0 && origNumHMetrics*4 <= len(hmtxTbl) {
		lastAdv = binary.BigEndian.Uint16(hmtxTbl[(origNumHMetrics-1)*4 : (origNumHMetrics-1)*4+2])
	}

	synthesizedNotdef := false
	for newID, oldID := range oldGIDs {
		binary.BigEndian.PutUint32(newLoca[newID*4:newID*4+4], uint32(newGlyf.Len()))
		sOff, eOff, err := getGlyphSpan(oldID)
		var gCopy []byte
		if err == nil && eOff > sOff {
			gCopy = make([]byte, eOff-sOff)
			copy(gCopy, glyfTbl[sOff:eOff])
			if len(gCopy) >= 10 {
				numContours := int16(binary.BigEndian.Uint16(gCopy[0:2]))
				if numContours < 0 {
					gCopy = remapCompositeComponentGIDs(gCopy, oldToNew, !keepHinting)
				} else if !keepHinting && numContours > 0 {
					gCopy = stripSimpleGlyphInstructions(gCopy, int(numContours))
				}
			}
		} else if newID == 0 {
			// Ensure .notdef (GID 0) always carries a valid non-empty minimal box outline.
			gCopy = buildSimpleRectGlyph(80, 0, 520, 700)
			synthesizedNotdef = true
		}
		if len(gCopy) > 0 {
			newGlyf.Write(gCopy)
			for newGlyf.Len()%4 != 0 {
				newGlyf.WriteByte(0)
			}
		}

		// Copy horizontal metrics (advanceWidth, lsb)
		var adv uint16
		var lsb int16
		if oldID < origNumHMetrics && (oldID+1)*4 <= len(hmtxTbl) {
			adv = binary.BigEndian.Uint16(hmtxTbl[oldID*4 : oldID*4+2])
			lsb = int16(binary.BigEndian.Uint16(hmtxTbl[oldID*4+2 : oldID*4+4]))
		} else {
			adv = lastAdv
			lsbOff := origNumHMetrics*4 + (oldID-origNumHMetrics)*2
			if lsbOff >= 0 && lsbOff+2 <= len(hmtxTbl) {
				lsb = int16(binary.BigEndian.Uint16(hmtxTbl[lsbOff : lsbOff+2]))
			}
		}
		if newID == 0 && adv == 0 {
			adv = 600
		}
		binary.BigEndian.PutUint16(newHmtx[newID*4:newID*4+2], adv)
		binary.BigEndian.PutUint16(newHmtx[newID*4+2:newID*4+4], uint16(lsb))
	}
	binary.BigEndian.PutUint32(newLoca[newNumGlyphs*4:(newNumGlyphs+1)*4], uint32(newGlyf.Len()))

	// 5. Update head (long loca format=1, clear checkSumAdjustment), hhea, maxp
	newHead := append([]byte(nil), headTbl...)
	binary.BigEndian.PutUint32(newHead[8:12], 0)  // checkSumAdjustment reset before final calc
	binary.BigEndian.PutUint16(newHead[50:52], 1) // indexToLocFormat = 1 (long 32-bit offsets)

	newHhea := append([]byte(nil), hheaTbl...)
	binary.BigEndian.PutUint16(newHhea[34:36], uint16(newNumGlyphs))

	newMaxp := append([]byte(nil), maxpTbl...)
	binary.BigEndian.PutUint16(newMaxp[4:6], uint16(newNumGlyphs))
	if synthesizedNotdef && len(newMaxp) >= 10 {
		if binary.BigEndian.Uint16(newMaxp[6:8]) < 4 {
			binary.BigEndian.PutUint16(newMaxp[6:8], 4)
		}
		if binary.BigEndian.Uint16(newMaxp[8:10]) < 1 {
			binary.BigEndian.PutUint16(newMaxp[8:10], 1)
		}
	}
	// When hinting tables (cvt / fpgm / prep) are dropped atomically, zero out maxp v1.0 hinting counts.
	if !keepHinting && len(newMaxp) >= 28 && binary.BigEndian.Uint32(newMaxp[0:4]) == 0x00010000 {
		binary.BigEndian.PutUint16(newMaxp[14:16], 1) // maxZones = 1 (no twilight zone)
		binary.BigEndian.PutUint16(newMaxp[16:18], 0) // maxTwilightPoints
		binary.BigEndian.PutUint16(newMaxp[18:20], 0) // maxStorage
		binary.BigEndian.PutUint16(newMaxp[20:22], 0) // maxFunctionDefs
		binary.BigEndian.PutUint16(newMaxp[22:24], 0) // maxInstructionDefs
		binary.BigEndian.PutUint16(newMaxp[24:26], 0) // maxStackElements
		binary.BigEndian.PutUint16(newMaxp[26:28], 0) // maxSizeOfInstructions
	}

	// 6. Build minimal post Format 3.0 table (32 bytes, zero glyph name strings)
	newPost := make([]byte, 32)
	binary.BigEndian.PutUint32(newPost[0:4], 0x00030000) // Format 3.0
	if len(tables["post"]) >= 32 {
		copy(newPost[4:32], tables["post"][4:32])
	}

	// 7. Build standard cmap Format 4 table (platformID=3 encodingID=1 Windows Unicode BMP)
	runeToNewGID := make(map[uint16]uint16, len(runeToOldGID))
	for ch, oldG := range runeToOldGID {
		if ch >= 0 && ch <= 0xFFFF {
			if ng, ok := oldToNew[oldG]; ok {
				runeToNewGID[uint16(ch)] = ng
			}
		}
	}
	newCmap, err := buildCmapFormat4Table(runeToNewGID)
	if err != nil {
		return nil, err
	}

	// 8. Assemble table list sorted alphabetically by tag (TrueType spec requirement)
	subsetPSName := subsetTagPrefix([]byte(subsetSeed)) + "+DiagramForgeSubset"
	outTables := []sfntTableSlice{
		{tag: "cmap", data: newCmap},
		{tag: "glyf", data: newGlyf.Bytes()},
		{tag: "head", data: newHead},
		{tag: "hhea", data: newHhea},
		{tag: "hmtx", data: newHmtx},
		{tag: "loca", data: newLoca},
		{tag: "maxp", data: newMaxp},
		{tag: "name", data: buildMinimalNameTable(subsetPSName)},
		{tag: "post", data: newPost},
	}
	if os2, ok := tables["OS/2"]; ok && len(os2) > 0 {
		outTables = append(outTables, sfntTableSlice{tag: "OS/2", data: append([]byte(nil), os2...)})
	}
	// Preserve cvt / fpgm / prep atomically as a complete group only when all present tables fit budget.
	if keepHinting {
		for _, optTag := range hintTags {
			if td, ok := tables[optTag]; ok && len(td) > 0 {
				outTables = append(outTables, sfntTableSlice{tag: optTag, data: append([]byte(nil), td...)})
			}
		}
	}

	return packSFNTTables(outTables), nil
}

func extractCompositeComponentGIDs(gBytes []byte) []int {
	var gids []int
	off := 10
	for off+4 <= len(gBytes) {
		flags := binary.BigEndian.Uint16(gBytes[off : off+2])
		gid := int(binary.BigEndian.Uint16(gBytes[off+2 : off+4]))
		gids = append(gids, gid)
		off += 4
		if flags&0x0001 != 0 { // ARG_1_AND_2_ARE_WORDS
			off += 4
		} else {
			off += 2
		}
		if flags&0x0008 != 0 { // WE_HAVE_A_SCALE
			off += 2
		} else if flags&0x0040 != 0 { // WE_HAVE_AN_X_AND_Y_SCALE
			off += 4
		} else if flags&0x0080 != 0 { // WE_HAVE_A_TWO_BY_TWO
			off += 8
		}
		if flags&0x0020 == 0 { // MORE_COMPONENTS == 0
			break
		}
	}
	return gids
}

func stripSimpleGlyphInstructions(gBytes []byte, numContours int) []byte {
	if numContours <= 0 {
		return gBytes
	}
	instrLenOff := 10 + numContours*2
	if instrLenOff+2 > len(gBytes) {
		return gBytes
	}
	instrLen := int(binary.BigEndian.Uint16(gBytes[instrLenOff : instrLenOff+2]))
	if instrLen == 0 || instrLenOff+2+instrLen > len(gBytes) {
		return gBytes
	}
	out := make([]byte, 0, len(gBytes)-instrLen)
	out = append(out, gBytes[:instrLenOff]...)
	out = append(out, 0, 0)
	out = append(out, gBytes[instrLenOff+2+instrLen:]...)
	return out
}

func remapCompositeComponentGIDs(gBytes []byte, oldToNew map[int]uint16, stripInstructions bool) []byte {
	off := 10
	for off+4 <= len(gBytes) {
		flags := binary.BigEndian.Uint16(gBytes[off : off+2])
		if stripInstructions && flags&0x0100 != 0 { // clear WE_HAVE_INSTRUCTIONS
			flags &^= 0x0100
			binary.BigEndian.PutUint16(gBytes[off:off+2], flags)
		}
		oldGID := int(binary.BigEndian.Uint16(gBytes[off+2 : off+4]))
		if newGID, ok := oldToNew[oldGID]; ok {
			binary.BigEndian.PutUint16(gBytes[off+2:off+4], newGID)
		} else {
			binary.BigEndian.PutUint16(gBytes[off+2:off+4], 0)
		}
		off += 4
		if flags&0x0001 != 0 {
			off += 4
		} else {
			off += 2
		}
		if flags&0x0008 != 0 {
			off += 2
		} else if flags&0x0040 != 0 {
			off += 4
		} else if flags&0x0080 != 0 {
			off += 8
		}
		if flags&0x0020 == 0 {
			break
		}
	}
	if stripInstructions && off <= len(gBytes) {
		return gBytes[:off]
	}
	return gBytes
}

func subsetTagPrefix(seed []byte) string {
	sum := sha256.Sum256(seed)
	var tag [6]byte
	for i := 0; i < 6; i++ {
		tag[i] = 'A' + (sum[i] % 26)
	}
	return string(tag[:])
}

func buildCmapFormat4Table(mapping map[uint16]uint16) ([]byte, error) {
	type seg struct {
		start uint16
		end   uint16
		delta int16
	}
	codes := make([]uint16, 0, len(mapping))
	for c := range mapping {
		if c != 0xFFFF {
			codes = append(codes, c)
		}
	}
	sort.Slice(codes, func(i, j int) bool { return codes[i] < codes[j] })

	var segs []seg
	for _, c := range codes {
		gid := mapping[c]
		delta := int16(int32(gid) - int32(c))
		if len(segs) > 0 {
			last := &segs[len(segs)-1]
			if last.end+1 == c && last.delta == delta {
				last.end = c
				continue
			}
		}
		segs = append(segs, seg{start: c, end: c, delta: delta})
	}
	// Mandatory sentinel segment 0xFFFF
	segs = append(segs, seg{start: 0xFFFF, end: 0xFFFF, delta: 1})

	segCount := len(segs)
	// Format 4 subtable: 14 header + 2*segCount (endCode) + 2 (pad) + 2*segCount (startCode) + 2*segCount (idDelta) + 2*segCount (idRangeOffset)
	subLen := 16 + 8*segCount
	if subLen > 65535 {
		return nil, fmt.Errorf("cmap format 4 subtable length %d exceeds uint16 max 65535 (%d segments)", subLen, segCount)
	}

	segCountX2 := uint16(segCount * 2)
	entrySelector := uint16(0)
	searchRange := uint16(1)
	for searchRange*2 <= uint16(segCount) {
		searchRange *= 2
		entrySelector++
	}
	searchRange *= 2
	rangeShift := segCountX2 - searchRange

	sub := make([]byte, subLen)
	binary.BigEndian.PutUint16(sub[0:2], 4) // format 4
	binary.BigEndian.PutUint16(sub[2:4], uint16(subLen))
	binary.BigEndian.PutUint16(sub[4:6], 0) // language
	binary.BigEndian.PutUint16(sub[6:8], segCountX2)
	binary.BigEndian.PutUint16(sub[8:10], searchRange)
	binary.BigEndian.PutUint16(sub[10:12], entrySelector)
	binary.BigEndian.PutUint16(sub[12:14], rangeShift)

	endOff := 14
	startOff := endOff + 2*segCount + 2
	deltaOff := startOff + 2*segCount
	// idRangeOffset stays all zeros (direct delta mapping)
	for i, s := range segs {
		binary.BigEndian.PutUint16(sub[endOff+i*2:endOff+i*2+2], s.end)
		binary.BigEndian.PutUint16(sub[startOff+i*2:startOff+i*2+2], s.start)
		binary.BigEndian.PutUint16(sub[deltaOff+i*2:deltaOff+i*2+2], uint16(s.delta))
	}

	// cmap header: version(2) + numTables(2) + 1 encoding record (platformID=3, encodingID=1, offset=12)
	out := make([]byte, 12+len(sub))
	binary.BigEndian.PutUint16(out[0:2], 0)
	binary.BigEndian.PutUint16(out[2:4], 1)
	binary.BigEndian.PutUint16(out[4:6], 3) // Windows
	binary.BigEndian.PutUint16(out[6:8], 1) // Unicode BMP
	binary.BigEndian.PutUint32(out[8:12], 12)
	copy(out[12:], sub)
	return out, nil
}

func buildMinimalNameTable(psName string) []byte {
	// Include nameID 1 (Family), 2 (Subfamily), 4 (Full), 6 (PostScript) in Platform 3 Encoding 1 (UTF-16BE)
	// and Platform 1 Encoding 0 (Mac Roman ASCII) so gopdf and sfnt both find PostScriptName cleanly.
	records := []struct {
		platformID uint16
		encodingID uint16
		langID     uint16
		nameID     uint16
		data       []byte
	}{
		{1, 0, 0, 1, []byte(psName)},
		{1, 0, 0, 2, []byte("Regular")},
		{1, 0, 0, 4, []byte(psName)},
		{1, 0, 0, 6, []byte(psName)},
		{3, 1, 0x0409, 1, encodeUTF16BE(psName)},
		{3, 1, 0x0409, 2, encodeUTF16BE("Regular")},
		{3, 1, 0x0409, 4, encodeUTF16BE(psName)},
		{3, 1, 0x0409, 6, encodeUTF16BE(psName)},
	}
	headerLen := 6 + len(records)*12
	var strPool bytes.Buffer
	buf := make([]byte, headerLen)
	binary.BigEndian.PutUint16(buf[0:2], 0) // format 0
	binary.BigEndian.PutUint16(buf[2:4], uint16(len(records)))
	binary.BigEndian.PutUint16(buf[4:6], uint16(headerLen))

	for i, rec := range records {
		off := 6 + i*12
		strOff := strPool.Len()
		strPool.Write(rec.data)
		binary.BigEndian.PutUint16(buf[off:off+2], rec.platformID)
		binary.BigEndian.PutUint16(buf[off+2:off+4], rec.encodingID)
		binary.BigEndian.PutUint16(buf[off+4:off+6], rec.langID)
		binary.BigEndian.PutUint16(buf[off+6:off+8], rec.nameID)
		binary.BigEndian.PutUint16(buf[off+8:off+10], uint16(len(rec.data)))
		binary.BigEndian.PutUint16(buf[off+10:off+12], uint16(strOff))
	}
	return append(buf, strPool.Bytes()...)
}

func encodeUTF16BE(s string) []byte {
	out := make([]byte, 0, len(s)*2)
	for _, r := range s {
		out = append(out, byte(r>>8), byte(r&0xFF))
	}
	return out
}

func sfntChecksum(data []byte) uint32 {
	var sum uint32
	n := len(data)
	for i := 0; i < n; i += 4 {
		var w uint32
		for j := 0; j < 4; j++ {
			w <<= 8
			if i+j < n {
				w |= uint32(data[i+j])
			}
		}
		sum += w
	}
	return sum
}

func packSFNTTables(tables []sfntTableSlice) []byte {
	sort.Slice(tables, func(i, j int) bool { return tables[i].tag < tables[j].tag })
	numTables := len(tables)
	entrySelector := uint16(0)
	searchRange := uint16(1)
	for searchRange*2 <= uint16(numTables) {
		searchRange *= 2
		entrySelector++
	}
	searchRange *= 16
	rangeShift := uint16(numTables)*16 - searchRange

	dirSize := 12 + numTables*16
	totalSize := dirSize
	for _, t := range tables {
		padded := (len(t.data) + 3) &^ 3
		totalSize += padded
	}

	out := make([]byte, totalSize)
	// TrueType magic 0x00010000 (universally accepted by gopdf & sfnt)
	binary.BigEndian.PutUint32(out[0:4], 0x00010000)
	binary.BigEndian.PutUint16(out[4:6], uint16(numTables))
	binary.BigEndian.PutUint16(out[6:8], searchRange)
	binary.BigEndian.PutUint16(out[8:10], entrySelector)
	binary.BigEndian.PutUint16(out[10:12], rangeShift)

	dataOff := dirSize
	headOff := -1
	for i, t := range tables {
		recOff := 12 + i*16
		copy(out[recOff:recOff+4], t.tag)
		binary.BigEndian.PutUint32(out[recOff+4:recOff+8], sfntChecksum(t.data))
		binary.BigEndian.PutUint32(out[recOff+8:recOff+12], uint32(dataOff))
		binary.BigEndian.PutUint32(out[recOff+12:recOff+16], uint32(len(t.data)))
		if t.tag == "head" {
			headOff = dataOff
		}
		copy(out[dataOff:dataOff+len(t.data)], t.data)
		dataOff += (len(t.data) + 3) &^ 3
	}

	// Recompute head.checkSumAdjustment = 0xB1B0AFBA - fullFileChecksum
	if headOff >= 0 && headOff+12 <= len(out) {
		adj := uint32(0xB1B0AFBA) - sfntChecksum(out)
		binary.BigEndian.PutUint32(out[headOff+8:headOff+12], adj)
	}
	return out
}

// buildBuiltinMinimalLatinTTF synthesizes a valid, self-contained ~2KB TrueType (.ttf)
// font covering ASCII 0x20..0x7E, '□' (U+25A1), and '…' (U+2026) so clean-room containers
// without any host/data fonts can still export pure-Latin PDFs cleanly (C-07).
func buildBuiltinMinimalLatinTTF() []byte {
	const unitsPerEm = 1000
	runes := make([]rune, 0, 98)
	for r := rune(0x20); r <= 0x7E; r++ {
		runes = append(runes, r)
	}
	runes = append(runes, '…', '□')

	numGlyphs := 1 + len(runes) // GID 0 = .notdef, GID 1..N = runes
	// Minimal simple rectangular box glyph (used for .notdef & visible glyphs in headless fallback)
	boxGlyph := buildSimpleRectGlyph(80, 0, 520, 700)
	emptyGlyph := []byte{}

	var glyf bytes.Buffer
	loca := make([]byte, (numGlyphs+1)*4)
	hmtx := make([]byte, numGlyphs*4)
	cmapMap := make(map[uint16]uint16, len(runes))

	writeGlyph := func(gid int, g []byte, adv uint16) {
		binary.BigEndian.PutUint32(loca[gid*4:gid*4+4], uint32(glyf.Len()))
		if len(g) > 0 {
			glyf.Write(g)
			for glyf.Len()%4 != 0 {
				glyf.WriteByte(0)
			}
		}
		binary.BigEndian.PutUint16(hmtx[gid*4:gid*4+2], adv)
		binary.BigEndian.PutUint16(hmtx[gid*4+2:gid*4+4], 50)
	}

	writeGlyph(0, boxGlyph, 600)
	for i, r := range runes {
		gid := i + 1
		cmapMap[uint16(r)] = uint16(gid)
		if r == ' ' {
			writeGlyph(gid, emptyGlyph, 320)
		} else {
			writeGlyph(gid, boxGlyph, 600)
		}
	}
	binary.BigEndian.PutUint32(loca[numGlyphs*4:(numGlyphs+1)*4], uint32(glyf.Len()))

	head := make([]byte, 54)
	binary.BigEndian.PutUint32(head[0:4], 0x00010000)
	binary.BigEndian.PutUint32(head[4:8], 0x00010000)
	binary.BigEndian.PutUint32(head[12:16], 0x5F0F3CF5) // magicNumber
	binary.BigEndian.PutUint16(head[16:18], 0x000B)     // flags
	binary.BigEndian.PutUint16(head[18:20], unitsPerEm)
	binary.BigEndian.PutUint16(head[36:38], 0)          // xMin
	binary.BigEndian.PutUint16(head[38:40], uint16(0xFF38)) // yMin = -200
	binary.BigEndian.PutUint16(head[40:42], 600)        // xMax
	binary.BigEndian.PutUint16(head[42:44], 800)        // yMax
	binary.BigEndian.PutUint16(head[46:48], 8)          // lowestRecPPEM
	binary.BigEndian.PutUint16(head[48:50], 2)          // fontDirectionHint
	binary.BigEndian.PutUint16(head[50:52], 1)          // indexToLocFormat = long

	hhea := make([]byte, 36)
	binary.BigEndian.PutUint32(hhea[0:4], 0x00010000)
	binary.BigEndian.PutUint16(hhea[4:6], 800)          // ascender
	binary.BigEndian.PutUint16(hhea[6:8], uint16(0xFF38)) // descender = -200
	binary.BigEndian.PutUint16(hhea[10:12], 600)        // advanceWidthMax
	binary.BigEndian.PutUint16(hhea[18:20], 1)          // caretSlopeRise
	binary.BigEndian.PutUint16(hhea[34:36], uint16(numGlyphs))

	maxp := make([]byte, 32)
	binary.BigEndian.PutUint32(maxp[0:4], 0x00010000)
	binary.BigEndian.PutUint16(maxp[4:6], uint16(numGlyphs))
	binary.BigEndian.PutUint16(maxp[6:8], 4) // maxPoints
	binary.BigEndian.PutUint16(maxp[8:10], 1) // maxContours

	os2 := make([]byte, 96)
	binary.BigEndian.PutUint16(os2[0:2], 4)             // version 4
	binary.BigEndian.PutUint16(os2[2:4], 600)           // xAvgCharWidth
	binary.BigEndian.PutUint16(os2[4:6], 400)           // usWeightClass
	binary.BigEndian.PutUint16(os2[6:8], 5)             // usWidthClass
	binary.BigEndian.PutUint16(os2[64:66], 0x0020)      // usFirstCharIndex
	binary.BigEndian.PutUint16(os2[66:68], 0x25A1)      // usLastCharIndex
	binary.BigEndian.PutUint16(os2[68:70], 800)         // sTypoAscender
	binary.BigEndian.PutUint16(os2[70:72], uint16(0xFF38)) // sTypoDescender = -200
	binary.BigEndian.PutUint16(os2[74:76], 800)         // usWinAscent
	binary.BigEndian.PutUint16(os2[76:78], 200)         // usWinDescent
	binary.BigEndian.PutUint16(os2[86:88], 500)         // sxHeight
	binary.BigEndian.PutUint16(os2[88:90], 700)         // sCapHeight

	post := make([]byte, 32)
	binary.BigEndian.PutUint32(post[0:4], 0x00030000)

	cmapBytes, _ := buildCmapFormat4Table(cmapMap)
	return packSFNTTables([]sfntTableSlice{
		{tag: "OS/2", data: os2},
		{tag: "cmap", data: cmapBytes},
		{tag: "glyf", data: glyf.Bytes()},
		{tag: "head", data: head},
		{tag: "hhea", data: hhea},
		{tag: "hmtx", data: hmtx},
		{tag: "loca", data: loca},
		{tag: "maxp", data: maxp},
		{tag: "name", data: buildMinimalNameTable("DiagramForgeLatin")},
		{tag: "post", data: post},
	})
}

func buildSimpleRectGlyph(xMin, yMin, xMax, yMax int16) []byte {
	// 1 contour, 4 points: (xMin,yMin) -> (xMax,yMin) -> (xMax,yMax) -> (xMin,yMax)
	var b bytes.Buffer
	w16 := func(v int16) {
		var tmp [2]byte
		binary.BigEndian.PutUint16(tmp[:], uint16(v))
		b.Write(tmp[:])
	}
	w16(1) // numberOfContours
	w16(xMin)
	w16(yMin)
	w16(xMax)
	w16(yMax)
	w16(3) // endPtsOfContours[0] = 3
	w16(0) // instructionLength = 0
	// 4 flags: on-curve (0x01) + 2-byte signed deltas (0)
	b.Write([]byte{0x01, 0x01, 0x01, 0x01})
	// X deltas: xMin, (xMax-xMin), 0, -(xMax-xMin)
	w16(xMin)
	w16(xMax - xMin)
	w16(0)
	w16(-(xMax - xMin))
	// Y deltas: yMin, 0, (yMax-yMin), 0
	w16(yMin)
	w16(0)
	w16(yMax - yMin)
	w16(0)
	return b.Bytes()
}

// ---- SVG <path d="..."> Glyph Outline Extractor (POST /api/v1/export/glyph-paths) ----

// ExtractGlyphPaths extracts deduplicated SVG vector glyph outlines using sfnt.Font.LoadGlyph.
func (r *FontRegistry) ExtractGlyphPaths(ctx context.Context, req GlyphPathsRequest) (*GlyphPathsResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, errExp(statusGatewayTimeout, "DFG_EXP_TIMEOUT", "context_deadline_exceeded", err.Error(), nil)
	}
	role := strings.ToLower(strings.TrimSpace(req.FontRole))
	if role == "" {
		role = "formal"
	}
	if role != "formal" && role != "sketch" {
		return nil, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "invalid_font_role",
			fmt.Sprintf("invalid fontRole %q (expected formal|sketch)", req.FontRole), nil)
	}

	unitsPerEm := req.UnitsPerEm
	if unitsPerEm <= 0 || unitsPerEm > 4096 {
		unitsPerEm = 1000
	}

	// Deduplicate runes and enforce hard cap <= 2,000
	seen := make(map[rune]bool)
	unique := make([]rune, 0, len(req.Runes))
	for _, ch := range req.Runes {
		if ch == '\n' || ch == '\r' {
			continue
		}
		if !seen[ch] {
			seen[ch] = true
			unique = append(unique, ch)
		}
	}
	if len(unique) > MaxGlyphPathRunes {
		return nil, errExp(statusBadRequest, "DFG_EXP_INVALID_SCENE", "glyph_runes_limit_exceeded",
			fmt.Sprintf("unique runes %d exceeds max %d", len(unique), MaxGlyphPathRunes), nil)
	}

	needsCJK := containsCJK(unique)
	fontID, err := r.SelectFontForRole(role, needsCJK, true)
	if err != nil {
		return nil, err
	}

	_, _, parsed, err := r.AcquireActiveTrueType(fontID)
	if err != nil {
		return nil, errExp(statusInternalServerError, "DFG_EXP_FONT_SUBSET_FAILED", "sfnt_subset_error", err.Error(), nil)
	}

	var buf sfnt.Buffer
	ppem := fixed.Int26_6(unitsPerEm << 6)
	metrics, err := parsed.Metrics(&buf, ppem, 0)
	ascent := float64(unitsPerEm) * 0.85
	descent := -float64(unitsPerEm) * 0.15
	if err == nil {
		ascent = math.Round(float64(metrics.Ascent) / 64.0)
		descent = -math.Round(float64(metrics.Descent) / 64.0)
	}

	glyphs := make(map[string]GlyphPathEntry, len(unique))
	var missing []string
	for _, ch := range unique {
		if ch > 0xFFFF {
			missing = append(missing, string(ch))
			continue
		}
		gid, err := parsed.GlyphIndex(&buf, ch)
		if err != nil || gid == 0 {
			missing = append(missing, string(ch))
			continue
		}
		adv, err := parsed.GlyphAdvance(&buf, gid, ppem, 0)
		if err != nil {
			missing = append(missing, string(ch))
			continue
		}
		segs, err := parsed.LoadGlyph(&buf, gid, ppem, nil)
		if err != nil {
			missing = append(missing, string(ch))
			continue
		}
		d := sfntSegmentsToSVGPath(segs)
		glyphs[string(ch)] = GlyphPathEntry{
			D:       d,
			Advance: math.Round(float64(adv)/64.0*10) / 10,
		}
	}

	if missing == nil {
		missing = []string{}
	}
	return &GlyphPathsResult{
		FontID:       fontID,
		UnitsPerEm:   unitsPerEm,
		Ascent:       ascent,
		Descent:      descent,
		Glyphs:       glyphs,
		MissingRunes: missing,
	}, nil
}

func sfntSegmentsToSVGPath(segs sfnt.Segments) string {
	var b strings.Builder
	f := func(v fixed.Int26_6) string {
		n := math.Round(float64(v)/64.0*10) / 10
		if n == math.Trunc(n) {
			return fmt.Sprintf("%.0f", n)
		}
		return fmt.Sprintf("%.1f", n)
	}
	hasMove := false
	for _, seg := range segs {
		switch seg.Op {
		case sfnt.SegmentOpMoveTo:
			if hasMove {
				b.WriteByte('Z')
			}
			fmt.Fprintf(&b, "M%s %s", f(seg.Args[0].X), f(seg.Args[0].Y))
			hasMove = true
		case sfnt.SegmentOpLineTo:
			fmt.Fprintf(&b, "L%s %s", f(seg.Args[0].X), f(seg.Args[0].Y))
		case sfnt.SegmentOpQuadTo:
			fmt.Fprintf(&b, "Q%s %s %s %s",
				f(seg.Args[0].X), f(seg.Args[0].Y),
				f(seg.Args[1].X), f(seg.Args[1].Y))
		case sfnt.SegmentOpCubeTo:
			fmt.Fprintf(&b, "C%s %s %s %s %s %s",
				f(seg.Args[0].X), f(seg.Args[0].Y),
				f(seg.Args[1].X), f(seg.Args[1].Y),
				f(seg.Args[2].X), f(seg.Args[2].Y))
		}
	}
	if hasMove {
		b.WriteByte('Z')
	}
	return b.String()
}

// measureTextWidthSFNT computes the true horizontal advance width (in logical px at fontSize)
// using sfnt.Font with automatic fallback to latinFont when a glyph is missing in primaryFont.
func measureTextWidthSFNT(primary, latin *sfnt.Font, text string, fontSize float64) float64 {
	if text == "" || fontSize <= 0 {
		return 0
	}
	var buf sfnt.Buffer
	ppem := fixed.Int26_6(math.Round(fontSize * 64.0))
	total := 0.0
	for _, r := range text {
		total += measureRuneWidthSFNT(primary, latin, &buf, r, ppem, fontSize)
	}
	return total
}

func measureRuneWidthSFNT(primary, latin *sfnt.Font, buf *sfnt.Buffer, r rune, ppem fixed.Int26_6, fontSize float64) float64 {
	if r > 0xFFFF {
		r = '□'
	}
	if primary != nil {
		if gid, err := primary.GlyphIndex(buf, r); err == nil && gid != 0 {
			if adv, err := primary.GlyphAdvance(buf, gid, ppem, 0); err == nil {
				return float64(adv) / 64.0
			}
		}
	}
	if latin != nil {
		if gid, err := latin.GlyphIndex(buf, r); err == nil && gid != 0 {
			if adv, err := latin.GlyphAdvance(buf, gid, ppem, 0); err == nil {
				return float64(adv) / 64.0
			}
		}
	}
	if r > 0x7f {
		return fontSize
	}
	return fontSize * 0.55
}
