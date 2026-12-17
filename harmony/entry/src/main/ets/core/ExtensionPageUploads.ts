/**
 * Pure TypeScript / ArkTS-strict contracts for extension page file uploads (#29546):
 * client validation, chunked upload protocol with progress reporting, and failure/cancel cleanup.
 *
 * Zero ArkUI or `@kit.*` imports so HarmonyOS host unit tests verify every rule directly.
 */

export const EXTENSION_UPLOAD_MIN_CHUNK_BYTES: number = 65536;
export const EXTENSION_UPLOAD_MAX_CHUNK_BYTES: number = 8 * 1024 * 1024;
export const EXTENSION_UPLOAD_MAX_BYTES: number = 1024 * 1024 * 1024;
export const EXTENSION_UPLOAD_MAX_FILES_CAP: number = 20;

export interface ExtensionUploadSpec {
  readonly accept: string[];
  readonly maxBytes: number;
  readonly maxFiles: number;
}

export interface ExtensionUploadFileMeta {
  readonly name: string;
  readonly size: number;
}

export interface ExtensionPickedFileSource extends ExtensionUploadFileMeta {
  readonly readChunk: (offset: number, length: number) => Promise<ArrayBuffer>;
}

export interface ExtensionUploadProgress {
  readonly name: string;
  readonly sent: number;
  readonly total: number;
  readonly fileIndex: number;
  readonly fileCount: number;
}

export type ExtensionUploadValidationCode =
  | 'upload_too_many'
  | 'upload_wrong_type'
  | 'upload_too_large'
  | 'upload_no_name';

export interface ExtensionUploadValidationError {
  readonly code: ExtensionUploadValidationCode;
  readonly name: string;
  readonly types: string;
  readonly sizeText: string;
  readonly maxFiles: number;
}

export interface ExtensionUploadValidationStrings {
  readonly tooManyOne: string;
  readonly tooManyOther: string;
  readonly wrongType: string;
  readonly tooLarge: string;
  readonly unavailable: string;
}

export interface ExtensionUploadTransport {
  startUpload: (path: string, body: Record<string, Object>, extraHeaders?: Record<string, string>) => Promise<Record<string, Object>>;
  putChunk: (path: string, bytes: ArrayBuffer, extraHeaders?: Record<string, string>) => Promise<Record<string, Object>>;
  cancelUpload: (path: string, extraHeaders?: Record<string, string>) => Promise<void>;
}

export interface ExtensionUploadRunOptions {
  readonly extensionId: string;
  readonly uiId: string;
  readonly files: readonly ExtensionPickedFileSource[];
  readonly transport: ExtensionUploadTransport;
  readonly managerId?: string;
  readonly onProgress?: (progress: ExtensionUploadProgress) => void;
  readonly isCancelled?: () => boolean;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function textVal(rec: Record<string, Object>, key: string): string {
  const val = rec[key];
  return typeof val === 'string' ? val as string : '';
}

function numVal(rec: Record<string, Object>, key: string): number {
  const val = rec[key];
  return typeof val === 'number' && Number.isFinite(val as number) ? val as number : 0;
}

function interpolate(template: string, vars: Record<string, string>): string {
  let out = template;
  const keys = Object.keys(vars);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    out = out.split('{' + key + '}').join(vars[key]);
  }
  return out;
}

/** Parses UIPlace.upload declaration (`{accept, max_bytes, max_files?}`). */
export function parseExtensionUploadSpec(raw: Object | null | undefined): ExtensionUploadSpec | undefined {
  const rec = asRecord(raw);
  if (!rec) return undefined;
  const rawAccept = rec['accept'];
  if (!Array.isArray(rawAccept)) return undefined;
  const accept: string[] = [];
  const seen = new Set<string>();
  const acceptList = rawAccept as Object[];
  for (let i = 0; i < acceptList.length && accept.length < 16; i++) {
    const item = typeof acceptList[i] === 'string' ? (acceptList[i] as string).trim().toLowerCase() : '';
    if (!item || !item.startsWith('.') || item.length < 2 || /[\s/\\]/.test(item)) continue;
    if (seen.has(item)) continue;
    seen.add(item);
    accept.push(item);
  }
  if (accept.length === 0) return undefined;

  const rawMaxBytes = rec['max_bytes'];
  if (typeof rawMaxBytes !== 'number' || !Number.isSafeInteger(rawMaxBytes as number)) return undefined;
  const maxBytes = rawMaxBytes as number;
  if (maxBytes < 1 || maxBytes > EXTENSION_UPLOAD_MAX_BYTES) return undefined;

  let maxFiles = 1;
  const rawMaxFiles = rec['max_files'];
  if (rawMaxFiles !== undefined && rawMaxFiles !== null) {
    if (typeof rawMaxFiles !== 'number' || !Number.isFinite(rawMaxFiles as number)) return undefined;
    maxFiles = Math.max(1, Math.min(EXTENSION_UPLOAD_MAX_FILES_CAP, Math.floor(rawMaxFiles as number)));
  }

  return {
    accept: accept,
    maxBytes: maxBytes,
    maxFiles: maxFiles
  };
}

/** Returns lowercase extension starting with `.` when present after position 0, else empty string. */
export function uploadFileExtension(name: string): string {
  const slashIdx = Math.max(name.lastIndexOf('/'), name.lastIndexOf('\\'));
  const leaf = slashIdx >= 0 ? name.slice(slashIdx + 1) : name;
  const dotIdx = leaf.lastIndexOf('.');
  return dotIdx > 0 ? leaf.slice(dotIdx).toLowerCase() : '';
}

/** Matches Web `sizeText` human-readable file limit formatting. */
export function formatUploadSizeText(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '0 B';
  if (bytes >= 1073741824 && bytes % 1073741824 === 0) return String(bytes / 1073741824) + ' GB';
  if (bytes >= 1048576) return String(Math.ceil(bytes / 1048576)) + ' MB';
  if (bytes >= 1024) return String(Math.ceil(bytes / 1024)) + ' KB';
  return String(Math.floor(bytes)) + ' B';
}

/** Validates picked files against page declaration before any upload chunk is sent. */
export function validateUploadFiles(
  spec: ExtensionUploadSpec,
  files: readonly ExtensionUploadFileMeta[]
): ExtensionUploadValidationError | undefined {
  const most = Math.max(spec.maxFiles, 1);
  if (files.length > most) {
    return {
      code: 'upload_too_many',
      name: '',
      types: spec.accept.join(', '),
      sizeText: formatUploadSizeText(spec.maxBytes),
      maxFiles: most
    };
  }
  for (let i = 0; i < files.length; i++) {
    const file = files[i];
    if (!file.name || !file.name.trim()) {
      return {
        code: 'upload_no_name',
        name: '',
        types: spec.accept.join(', '),
        sizeText: formatUploadSizeText(spec.maxBytes),
        maxFiles: most
      };
    }
    const ext = uploadFileExtension(file.name);
    if (!spec.accept.includes(ext)) {
      return {
        code: 'upload_wrong_type',
        name: file.name,
        types: spec.accept.join(', '),
        sizeText: formatUploadSizeText(spec.maxBytes),
        maxFiles: most
      };
    }
    if (!Number.isFinite(file.size) || file.size < 0 || file.size > spec.maxBytes) {
      return {
        code: 'upload_too_large',
        name: file.name,
        types: spec.accept.join(', '),
        sizeText: formatUploadSizeText(spec.maxBytes),
        maxFiles: most
      };
    }
  }
  return undefined;
}

export function formatUploadValidationMessage(
  err: ExtensionUploadValidationError,
  strings: ExtensionUploadValidationStrings
): string {
  if (err.code === 'upload_too_many') {
    const template = err.maxFiles === 1 ? strings.tooManyOne : strings.tooManyOther;
    return interpolate(template, { count: String(err.maxFiles) });
  }
  if (err.code === 'upload_wrong_type') {
    return interpolate(strings.wrongType, { name: err.name, types: err.types });
  }
  if (err.code === 'upload_too_large') {
    return interpolate(strings.tooLarge, { name: err.name, size: err.sizeText });
  }
  return strings.unavailable;
}

/** Builds `DocumentSelectOptions.fileSuffixFilters` (`['Files|.epub,.txt']`). */
export function buildDocumentPickerFilters(spec: ExtensionUploadSpec): string[] {
  if (!spec.accept.length) return [];
  return ['Files|' + spec.accept.join(',')];
}

export function extensionUploadStartPath(extensionId: string, uiId: string): string {
  return '/api/v1/extensions/' + encodeURIComponent(extensionId) + '/-/ui/' + encodeURIComponent(uiId) + '/uploads';
}

export function extensionUploadChunkPath(extensionId: string, uploadId: string, offset: number): string {
  return '/api/v1/extensions/' + encodeURIComponent(extensionId) + '/-/uploads/' + encodeURIComponent(uploadId) + '?offset=' + String(offset);
}

export function extensionUploadCancelPath(extensionId: string, uploadId: string): string {
  return '/api/v1/extensions/' + encodeURIComponent(extensionId) + '/-/uploads/' + encodeURIComponent(uploadId);
}

/**
 * Sequentially starts and uploads each picked file in chunks bounded by server `chunk_bytes`
 * (`65536..8 MiB`), emitting progress updates and cleaning up all created uploads on failure/cancellation.
 */
export async function uploadExtensionFiles(options: ExtensionUploadRunOptions): Promise<string[]> {
  const files = options.files;
  if (!files.length) return [];
  const extraHeaders: Record<string, string> | undefined = options.managerId
    ? { 'X-Persona-Manager': options.managerId }
    : undefined;

  let totalBytes = 0;
  for (let i = 0; i < files.length; i++) {
    totalBytes += Math.max(0, files[i].size);
  }
  const uploadTokens: string[] = [];
  let sentBytes = 0;

  try {
    for (let fileIndex = 0; fileIndex < files.length; fileIndex++) {
      if (options.isCancelled && options.isCancelled()) {
        throw new Error('upload_cancelled');
      }
      const file = files[fileIndex];
      if (options.onProgress) {
        options.onProgress({
          name: file.name,
          sent: sentBytes,
          total: totalBytes,
          fileIndex: fileIndex,
          fileCount: files.length
        });
      }
      const startPath = extensionUploadStartPath(options.extensionId, options.uiId);
      const started = await options.transport.startUpload(
        startPath,
        { name: file.name, size: file.size },
        extraHeaders
      );
      const uploadId = textVal(started, 'id');
      if (!uploadId) {
        throw new Error('extension_upload_invalid_response');
      }
      uploadTokens.push(uploadId);

      const serverChunk = Math.floor(numVal(started, 'chunk_bytes'));
      const chunkBytes = Math.max(
        EXTENSION_UPLOAD_MIN_CHUNK_BYTES,
        Math.min(EXTENSION_UPLOAD_MAX_CHUNK_BYTES, serverChunk > 0 ? serverChunk : EXTENSION_UPLOAD_MIN_CHUNK_BYTES)
      );

      for (let offset = 0; offset < file.size; offset += chunkBytes) {
        if (options.isCancelled && options.isCancelled()) {
          throw new Error('upload_cancelled');
        }
        const length = Math.min(chunkBytes, file.size - offset);
        const buffer = await file.readChunk(offset, length);
        if (options.isCancelled && options.isCancelled()) {
          throw new Error('upload_cancelled');
        }
        const chunkPath = extensionUploadChunkPath(options.extensionId, uploadId, offset);
        await options.transport.putChunk(chunkPath, buffer, extraHeaders);
        sentBytes += length;
        if (options.onProgress) {
          options.onProgress({
            name: file.name,
            sent: sentBytes,
            total: totalBytes,
            fileIndex: fileIndex,
            fileCount: files.length
          });
        }
      }
    }
    return uploadTokens;
  } catch (error) {
    for (let i = 0; i < uploadTokens.length; i++) {
      const cancelPath = extensionUploadCancelPath(options.extensionId, uploadTokens[i]);
      try {
        await options.transport.cancelUpload(cancelPath, extraHeaders);
      } catch (_) {}
    }
    throw error as Error;
  }
}
