// Safe SVG Sanitizer + 256-entry LRU ImageBitmap Pool (D07 §6.2 & §7 X-01)
// Strictly NEVER mounts raw SVG into DOM via dangerouslySetInnerHTML.

const ALLOWED_TAGS = new Set([
  'svg',
  'path',
  'rect',
  'circle',
  'ellipse',
  'line',
  'polyline',
  'polygon',
  'g',
  'defs',
  'lineargradient',
  'radialgradient',
  'stop',
]);

const ALLOWED_PREVIEW_TAGS = new Set([
  ...ALLOWED_TAGS,
  'text',
  'tspan',
]);

const FORBIDDEN_PATTERNS = [
  /<\s*script\b/i,
  /<\s*foreignobject\b/i,
  /<\s*iframe\b/i,
  /<\s*object\b/i,
  /<\s*embed\b/i,
  /\bon[a-z]+\s*=/i,
  /javascript\s*:/i,
  /data\s*:\s*text\/html/i,
];

const HEX_COLOR_RE = /^#[0-9a-fA-F]{3,8}$/;

function sanitizeTintColor(tintColor?: string): string | undefined {
  if (tintColor === undefined) return undefined;
  const trimmed = tintColor.trim();
  return HEX_COLOR_RE.test(trimmed) ? trimmed : '#4F46E5';
}

function sanitizeElementAttributes(el: Element): void {
  for (const attr of Array.from(el.attributes)) {
    const name = attr.name.toLowerCase();
    const val = attr.value.trim().toLowerCase();
    if (
      name === 'style' ||
      name === 'href' ||
      name === 'xlink:href' ||
      name.endsWith(':href') ||
      name.startsWith('on') ||
      val.includes('javascript:') ||
      val.includes('vbscript:') ||
      val.includes('data:text/html')
    ) {
      el.removeAttribute(attr.name);
    }
  }
}

export interface SanitizeSvgResult {
  safe: boolean;
  svg: string;
  code?: string;
}

function sanitizeSvgWithTags(rawSvg: string, allowedTags: Set<string>, tintColor?: string): SanitizeSvgResult {
  const trimmed = rawSvg.trim();
  if (!trimmed || trimmed.length > 256 * 1024) {
    return { safe: false, svg: '', code: 'DFG_WEB_SVG_UNSAFE_PAYLOAD' };
  }
  for (const re of FORBIDDEN_PATTERNS) {
    if (re.test(trimmed)) {
      return { safe: false, svg: '', code: 'DFG_WEB_SVG_UNSAFE_PAYLOAD' };
    }
  }

  const safeTint = sanitizeTintColor(tintColor);

  // Browser DOMParser whitelist sanitization when available
  if (typeof DOMParser !== 'undefined') {
    const parser = new DOMParser();
    const doc = parser.parseFromString(trimmed, 'image/svg+xml');
    if (doc.querySelector('parsererror')) {
      return { safe: false, svg: '', code: 'DFG_WEB_SVG_UNSAFE_PAYLOAD' };
    }
    const root = doc.documentElement;
    if (!root || root.tagName.toLowerCase() !== 'svg') {
      return { safe: false, svg: '', code: 'DFG_WEB_SVG_UNSAFE_PAYLOAD' };
    }
    sanitizeElementAttributes(root);
    const walk = (el: Element): void => {
      const children = Array.from(el.children);
      for (const child of children) {
        const tag = child.tagName.toLowerCase();
        if (!allowedTags.has(tag)) {
          child.remove();
          continue;
        }
        sanitizeElementAttributes(child);
        walk(child);
      }
    };
    walk(root);
    let serialized = new XMLSerializer().serializeToString(root);
    if (safeTint) {
      serialized = serialized.replace(/currentColor/g, safeTint);
    }
    return { safe: true, svg: serialized };
  }

  // Headless fallback: strip style, href, xlink:href, and on* attributes even without DOMParser
  let out = trimmed
    .replace(/\s+(?:style|href|xlink:href|on[a-z]+)\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)/gi, '');
  if (safeTint) {
    out = out.replace(/currentColor/g, safeTint);
  }
  return { safe: true, svg: out };
}

export function sanitizeSvgForBitmap(rawSvg: string, tintColor?: string): SanitizeSvgResult {
  return sanitizeSvgWithTags(rawSvg, ALLOWED_TAGS, tintColor);
}

/** Sanitizes diagram / snapshot / project preview SVGs while preserving safe <text> / <tspan> labels. */
export function sanitizePreviewSvg(rawSvg: string): SanitizeSvgResult {
  return sanitizeSvgWithTags(rawSvg, ALLOWED_PREVIEW_TAGS);
}

const MAX_BITMAP_POOL = 256;

class IconBitmapPool {
  private readonly svgCache = new Map<string, string>();
  private readonly bitmapCache = new Map<string, ImageBitmap>();
  private readonly inflight = new Map<string, Promise<ImageBitmap | null>>();
  // Keys whose load/rasterization failed: prevents re-fetching on every static-layer repaint (pan/zoom frames).
  private readonly failedKeys = new Set<string>();
  private readonly dataUrlCache = new Map<string, string>();
  private onLoadedCallback: (() => void) | null = null;

  public setOnLoaded(cb: (() => void) | null): void {
    this.onLoadedCallback = cb;
  }

  public registerSvg(iconRef: string, rawSvg: string): void {
    const res = sanitizeSvgForBitmap(rawSvg);
    if (res.safe) {
      this.svgCache.set(iconRef, res.svg);
      const prefix = `${iconRef}|`;
      for (const k of this.failedKeys) {
        if (k.startsWith(prefix)) this.failedKeys.delete(k);
      }
    }
  }

  public getSafeDataUrl(iconRef: string, rawSvg?: string, tintColor = '#4F46E5'): string | null {
    const cacheKey = `${iconRef}|${tintColor}`;
    const hit = this.dataUrlCache.get(cacheKey);
    if (hit) return hit;

    const src = rawSvg ?? this.svgCache.get(iconRef);
    if (!src) return null;
    const res = sanitizeSvgForBitmap(src, tintColor);
    if (!res.safe) return null;
    const url = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(res.svg)}`;
    if (this.dataUrlCache.size > 512) {
      const first = this.dataUrlCache.keys().next().value;
      if (first !== undefined) this.dataUrlCache.delete(first);
    }
    this.dataUrlCache.set(cacheKey, url);
    return url;
  }

  public getBitmap(iconRef: string, color = '#4F46E5', size = 64): ImageBitmap | null {
    const key = `${iconRef}|${color}|${size}`;
    const existing = this.bitmapCache.get(key);
    if (existing) {
      // LRU touch
      this.bitmapCache.delete(key);
      this.bitmapCache.set(key, existing);
      return existing;
    }

    if (!this.inflight.has(key) && !this.failedKeys.has(key)) {
      const p = this.loadAndRasterize(iconRef, color, size, key)
        .then((bmp) => {
          if (!bmp) this.failedKeys.add(key);
          return bmp;
        })
        .finally(() => {
          this.inflight.delete(key);
        });
      this.inflight.set(key, p);
    }
    return null;
  }

  private async loadAndRasterize(
    iconRef: string,
    color: string,
    size: number,
    key: string,
  ): Promise<ImageBitmap | null> {
    if (typeof createImageBitmap !== 'function' || typeof Blob === 'undefined') return null;

    let rawSvg = this.svgCache.get(iconRef);
    if (!rawSvg) {
      rawSvg = await this.fetchIconSvg(iconRef);
      if (!rawSvg) return null;
    }

    const sanitized = sanitizeSvgForBitmap(rawSvg, color);
    if (!sanitized.safe) return null;

    try {
      const svgWithDims = sanitized.svg.replace(
        /<svg\b([^>]*)>/i,
        (_m, attrs: string) => {
          const hasW = /\bwidth\s*=/.test(attrs);
          const hasH = /\bheight\s*=/.test(attrs);
          return `<svg${attrs}${hasW ? '' : ` width="${size}"`}${hasH ? '' : ` height="${size}"`}>`;
        },
      );
      let bitmap: ImageBitmap | null = null;
      if (typeof Image !== 'undefined' && typeof document !== 'undefined') {
        const dataUrl = `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svgWithDims)}`;
        bitmap = await new Promise<ImageBitmap | null>((resolve) => {
          const img = new Image();
          img.onload = () => {
            const c = document.createElement('canvas');
            c.width = size;
            c.height = size;
            const c2d = c.getContext('2d');
            if (!c2d) {
              resolve(null);
              return;
            }
            c2d.drawImage(img, 0, 0, size, size);
            createImageBitmap(c)
              .then((bmp) => resolve(bmp))
              .catch(() => resolve(null));
          };
          img.onerror = () => resolve(null);
          img.src = dataUrl;
        });
      }
      if (!bitmap) {
        const blob = new Blob([svgWithDims], { type: 'image/svg+xml;charset=utf-8' });
        bitmap = await createImageBitmap(blob, {
          resizeWidth: size,
          resizeHeight: size,
        });
      }
      if (!bitmap) return null;
      this.insertBitmap(key, bitmap);
      this.onLoadedCallback?.();
      return bitmap;
    } catch {
      return null;
    }
  }

  private async fetchIconSvg(iconRef: string): Promise<string | undefined> {
    try {
      const resp = await fetch(`/api/v1/assets/icons/svg?ref=${encodeURIComponent(iconRef)}`, {
        credentials: 'include',
      });
      if (resp.ok) {
        const text = await resp.text();
        if (text.includes('<svg')) {
          this.svgCache.set(iconRef, text);
          return text;
        }
      }
    } catch {
      // ignore network fallback
    }
    return undefined;
  }

  private insertBitmap(key: string, bmp: ImageBitmap): void {
    while (this.bitmapCache.size >= MAX_BITMAP_POOL) {
      const oldest = this.bitmapCache.keys().next().value;
      if (oldest === undefined) break;
      const oldBmp = this.bitmapCache.get(oldest);
      this.bitmapCache.delete(oldest);
      try {
        oldBmp?.close();
      } catch {
        // ignore
      }
    }
    this.bitmapCache.set(key, bmp);
  }

  public clear(): void {
    for (const bmp of this.bitmapCache.values()) {
      try {
        bmp.close();
      } catch {
        // ignore
      }
    }
    this.bitmapCache.clear();
    this.failedKeys.clear();
  }

  public get size(): number {
    return this.bitmapCache.size;
  }
}

export const iconBitmapPool = new IconBitmapPool();
