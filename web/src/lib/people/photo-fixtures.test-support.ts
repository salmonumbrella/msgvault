import { vi } from 'vitest';

/**
 * jsdom decodes and draws nothing. The fake decodes every file to the given size and "encodes" a canvas
 * as its own dimensions, so a test can read what would be sent. Undo with unstubAllGlobals and restoreAllMocks.
 */
export function fakeImageCodec(width: number, height: number) {
  const decode = vi.fn(async () => ({ width, height, close: () => undefined }));
  vi.stubGlobal('createImageBitmap', decode);
  const drawImage = vi.fn();
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage } as unknown as ReturnType<HTMLCanvasElement['getContext']>);
  vi.spyOn(HTMLCanvasElement.prototype, 'toDataURL').mockImplementation(function (this: HTMLCanvasElement, type) {
    return `data:${type};base64,${btoa(`${this.width}x${this.height}`)}`;
  });
  return { decode, drawImage };
}
