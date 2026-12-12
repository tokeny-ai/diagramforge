/** Image attachments for AI copilot messages (whiteboard photos, diagram screenshots, sketches). */

export const MAX_MESSAGE_IMAGES = 4;
export const ACCEPTED_IMAGE_TYPES = ['image/png', 'image/jpeg', 'image/webp'];
/** Longest side sent to the model. */
const MAX_IMAGE_SIDE = 1600;
/** Data URL budget per image; the server rejects anything above 2 MB. */
const MAX_IMAGE_DATA_URL_CHARS = 1_900_000;
/** Below this longest side a still-too-large image is given up on. */
const MIN_IMAGE_SIDE = 320;
/** Longest side of the thumbnail kept in the persisted transcript. */
const THUMB_SIDE = 160;

export interface ComposerImage {
  id: string;
  /** JPEG data URL sent to the model. */
  dataUrl: string;
  /** Small JPEG data URL for thumbnails and the persisted transcript. */
  thumbUrl: string;
}

function newImageId(): string {
  return `img_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
}

/**
 * The images to resend when a message is retried. A message keeps its full images in memory only,
 * so after a page reload only thumbnails remain: then the result is `null` and the user has to attach
 * the pictures again, since a thumbnail is far too small to rebuild a diagram from.
 */
export function imagesForRetry(
  images: ReadonlyArray<{ thumbUrl: string; dataUrl?: string }> | undefined,
): ComposerImage[] | null {
  if (!images || images.length === 0) return [];
  const out: ComposerImage[] = [];
  for (const img of images) {
    if (!img.dataUrl) return null;
    out.push({ id: newImageId(), dataUrl: img.dataUrl, thumbUrl: img.thumbUrl });
  }
  return out;
}

/** Scales `width`×`height` down (never up) so the longest side is at most `maxSide`. */
export function fitImageSize(
  width: number,
  height: number,
  maxSide: number,
): { width: number; height: number } {
  const scale = Math.min(1, maxSide / Math.max(width, height, 1));
  return {
    width: Math.max(1, Math.round(width * scale)),
    height: Math.max(1, Math.round(height * scale)),
  };
}

function renderJpegDataUrl(bitmap: ImageBitmap, maxSide: number, quality: number): string {
  const { width, height } = fitImageSize(bitmap.width, bitmap.height, maxSide);
  const canvas = document.createElement('canvas');
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext('2d');
  if (!ctx) throw new Error('浏览器无法处理图片');
  // JPEG has no alpha: flatten transparent areas onto white instead of black.
  ctx.fillStyle = '#FFFFFF';
  ctx.fillRect(0, 0, width, height);
  ctx.drawImage(bitmap, 0, 0, width, height);
  return canvas.toDataURL('image/jpeg', quality);
}

/**
 * Decodes an image file, downscales it to at most 1600 px and encodes it as JPEG within the
 * per-image data URL budget (lowering quality first, then size), plus a small thumbnail.
 */
export async function encodeImageAttachment(file: File): Promise<ComposerImage> {
  const bitmap = await createImageBitmap(file);
  try {
    let maxSide = MAX_IMAGE_SIDE;
    let quality = 0.85;
    let dataUrl = renderJpegDataUrl(bitmap, maxSide, quality);
    while (dataUrl.length > MAX_IMAGE_DATA_URL_CHARS) {
      if (quality > 0.6) {
        quality -= 0.15;
      } else {
        maxSide = Math.round(maxSide * 0.75);
        if (maxSide < MIN_IMAGE_SIDE) throw new Error('图片过大，无法压缩到 2 MB 以内');
      }
      dataUrl = renderJpegDataUrl(bitmap, maxSide, quality);
    }
    return {
      id: newImageId(),
      dataUrl,
      thumbUrl: renderJpegDataUrl(bitmap, THUMB_SIDE, 0.7),
    };
  } finally {
    bitmap.close();
  }
}
