const STORAGE_PREFIX = 'suox-';
const LEGACY_STORAGE_PREFIX = 'tuu-sftp-';

export interface SimpleStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

/**
 * Reads a persisted preference under `suox-<suffix>`, transparently migrating
 * any pre-rename `tuu-sftp-<suffix>` value on first access.
 */
export function getStoredPref(suffix: string, storage: SimpleStorage = localStorage): string | null {
  const key = `${STORAGE_PREFIX}${suffix}`;
  const legacyKey = `${LEGACY_STORAGE_PREFIX}${suffix}`;
  try {
    const value = storage.getItem(key);
    if (value !== null) return value;
    const legacy = storage.getItem(legacyKey);
    if (legacy !== null) {
      storage.setItem(key, legacy);
      storage.removeItem(legacyKey);
      return legacy;
    }
  } catch {
    // Ignore storage access errors.
  }
  return null;
}

export function setStoredPref(suffix: string, value: string, storage: SimpleStorage = localStorage): void {
  const key = `${STORAGE_PREFIX}${suffix}`;
  const legacyKey = `${LEGACY_STORAGE_PREFIX}${suffix}`;
  try {
    storage.setItem(key, value);
    storage.removeItem(legacyKey);
  } catch {
    // Ignore storage quota / privacy errors.
  }
}
