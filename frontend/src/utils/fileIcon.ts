export type FileIconKind =
  | 'folder'
  | 'folder-git'
  | 'symlink'
  | 'code-py'
  | 'code-js'
  | 'code-ts'
  | 'code-go'
  | 'code-rust'
  | 'code-c'
  | 'code-web'
  | 'code-generic'
  | 'shell'
  | 'json'
  | 'config'
  | 'markdown'
  | 'pdf'
  | 'text'
  | 'log'
  | 'spreadsheet'
  | 'database'
  | 'model'
  | 'image'
  | 'audio'
  | 'video'
  | 'archive'
  | 'key'
  | 'docker'
  | 'build'
  | 'executable'
  | 'binary'
  | 'default';

export interface FileIconDescriptor {
  kind: FileIconKind;
  colorClass: string;
}

const SPECIAL_FILES: Record<string, FileIconKind> = {
  dockerfile: 'docker',
  'docker-compose.yml': 'docker',
  'docker-compose.yaml': 'docker',
  'compose.yml': 'docker',
  'compose.yaml': 'docker',
  '.dockerignore': 'docker',
  makefile: 'build',
  gnumakefile: 'build',
  'cmakelists.txt': 'build',
  justfile: 'build',
  rakefile: 'build',
  'go.mod': 'code-go',
  'go.sum': 'code-go',
  'cargo.toml': 'code-rust',
  'cargo.lock': 'code-rust',
  'package.json': 'json',
  'package-lock.json': 'json',
  'tsconfig.json': 'code-ts',
  'pyproject.toml': 'code-py',
  'requirements.txt': 'code-py',
  '.gitignore': 'config',
  '.gitattributes': 'config',
  '.gitmodules': 'config',
  '.editorconfig': 'config',
  '.env': 'key',
  'id_rsa': 'key',
  'id_ed25519': 'key',
  'id_ecdsa': 'key',
  'authorized_keys': 'key',
  'known_hosts': 'key',
  license: 'text',
  'license.md': 'markdown',
  'license.txt': 'text',
};

const EXT_MAP: Record<string, FileIconKind> = {
  // Python & scientific notebooks
  py: 'code-py',
  pyi: 'code-py',
  pyx: 'code-py',
  ipynb: 'code-py',

  // JS / TS
  ts: 'code-ts',
  tsx: 'code-ts',
  mts: 'code-ts',
  cts: 'code-ts',
  js: 'code-js',
  jsx: 'code-js',
  mjs: 'code-js',
  cjs: 'code-js',

  // Go / Rust / C-family
  go: 'code-go',
  rs: 'code-rust',
  c: 'code-c',
  h: 'code-c',
  cc: 'code-c',
  cpp: 'code-c',
  cxx: 'code-c',
  hpp: 'code-c',
  hh: 'code-c',
  cu: 'code-c',
  cuh: 'code-c',

  // Web & markup
  html: 'code-web',
  htm: 'code-web',
  css: 'code-web',
  scss: 'code-web',
  sass: 'code-web',
  less: 'code-web',
  vue: 'code-web',
  svelte: 'code-web',
  xml: 'code-web',

  // Other languages
  java: 'code-generic',
  kt: 'code-generic',
  kts: 'code-generic',
  scala: 'code-generic',
  rb: 'code-generic',
  php: 'code-generic',
  lua: 'code-generic',
  zig: 'code-generic',
  swift: 'code-generic',
  r: 'code-generic',
  jl: 'code-generic',
  f90: 'code-generic',
  f95: 'code-generic',
  m: 'code-generic',
  pl: 'code-generic',
  dart: 'code-generic',
  ex: 'code-generic',
  exs: 'code-generic',
  hs: 'code-generic',

  // Shell & scripts
  sh: 'shell',
  bash: 'shell',
  zsh: 'shell',
  fish: 'shell',
  csh: 'shell',
  ksh: 'shell',
  ps1: 'shell',
  bat: 'shell',
  cmd: 'shell',
  slurm: 'shell',
  sbatch: 'shell',
  pbs: 'shell',

  // JSON
  json: 'json',
  jsonc: 'json',
  json5: 'json',
  jsonl: 'json',
  ndjson: 'json',

  // Config
  toml: 'config',
  yaml: 'config',
  yml: 'config',
  ini: 'config',
  cfg: 'config',
  conf: 'config',
  config: 'config',
  properties: 'config',
  env: 'config',
  service: 'config',
  timer: 'config',
  desktop: 'config',
  kdl: 'config',
  nix: 'config',

  // Markdown & Docs
  md: 'markdown',
  mdx: 'markdown',
  markdown: 'markdown',
  rst: 'markdown',
  org: 'markdown',
  tex: 'markdown',
  bib: 'markdown',
  pdf: 'pdf',
  txt: 'text',
  doc: 'text',
  docx: 'text',
  odt: 'text',
  rtf: 'text',
  log: 'log',
  out: 'log',
  err: 'log',

  // Data / Tables / DB / ML Models
  csv: 'spreadsheet',
  tsv: 'spreadsheet',
  xls: 'spreadsheet',
  xlsx: 'spreadsheet',
  ods: 'spreadsheet',
  parquet: 'spreadsheet',
  sql: 'database',
  db: 'database',
  sqlite: 'database',
  sqlite3: 'database',
  h5: 'database',
  hdf5: 'database',
  nc: 'database',
  pt: 'model',
  pth: 'model',
  ckpt: 'model',
  safetensors: 'model',
  onnx: 'model',
  pkl: 'model',
  pickle: 'model',
  npy: 'model',
  npz: 'model',
  gguf: 'model',

  // Images
  png: 'image',
  jpg: 'image',
  jpeg: 'image',
  gif: 'image',
  webp: 'image',
  svg: 'image',
  ico: 'image',
  bmp: 'image',
  tif: 'image',
  tiff: 'image',
  avif: 'image',
  eps: 'image',

  // Audio
  mp3: 'audio',
  wav: 'audio',
  flac: 'audio',
  ogg: 'audio',
  m4a: 'audio',
  aac: 'audio',
  opus: 'audio',

  // Video
  mp4: 'video',
  mkv: 'video',
  avi: 'video',
  mov: 'video',
  webm: 'video',
  wmv: 'video',
  flv: 'video',

  // Archives
  zip: 'archive',
  tar: 'archive',
  gz: 'archive',
  tgz: 'archive',
  bz2: 'archive',
  xz: 'archive',
  zst: 'archive',
  '7z': 'archive',
  rar: 'archive',
  deb: 'archive',
  rpm: 'archive',
  apk: 'archive',
  whl: 'archive',
  jar: 'archive',
  iso: 'archive',

  // Keys & Certificates
  pem: 'key',
  key: 'key',
  pub: 'key',
  crt: 'key',
  cer: 'key',
  p12: 'key',
  pfx: 'key',
  gpg: 'key',
  asc: 'key',

  // Compiled / Binary
  so: 'binary',
  dll: 'binary',
  dylib: 'binary',
  o: 'binary',
  a: 'binary',
  wasm: 'binary',
  bin: 'binary',
  elf: 'binary',
  exe: 'executable',
  appimage: 'executable',
};

const COLOR_MAP: Record<FileIconKind, string> = {
  folder: 'text-[var(--icon-folder)]',
  'folder-git': 'text-[var(--icon-folder)] opacity-80',
  symlink: 'text-[var(--accent-text)]',
  'code-py': 'text-[var(--icon-file)]',
  'code-ts': 'text-[var(--icon-file)]',
  'code-js': 'text-[var(--icon-file)]',
  'code-go': 'text-[var(--icon-file)]',
  'code-rust': 'text-[var(--icon-file)]',
  'code-c': 'text-[var(--icon-file)]',
  'code-web': 'text-[var(--icon-file)]',
  'code-generic': 'text-[var(--icon-file)]',
  shell: 'text-[var(--icon-file)]',
  json: 'text-[var(--icon-file)]',
  config: 'text-[var(--icon-file)]',
  markdown: 'text-[var(--icon-file)]',
  pdf: 'text-[var(--icon-file)]',
  text: 'text-[var(--icon-file)]',
  log: 'text-[var(--icon-file)]',
  spreadsheet: 'text-[var(--icon-file)]',
  database: 'text-[var(--icon-file)]',
  model: 'text-[var(--icon-file)]',
  image: 'text-[var(--icon-file)]',
  audio: 'text-[var(--icon-file)]',
  video: 'text-[var(--icon-file)]',
  archive: 'text-[var(--icon-file)]',
  key: 'text-[var(--status-warn)]',
  docker: 'text-[var(--icon-file)]',
  build: 'text-[var(--icon-file)]',
  executable: 'text-[var(--icon-file)]',
  binary: 'text-[var(--icon-file)]',
  default: 'text-[var(--icon-file)]',
};

export function classifyFileIcon(entry: {
  name: string;
  isDir: boolean;
  isSymlink?: boolean;
  mode?: number;
}): FileIconDescriptor {
  if (entry.isDir) {
    const kind: FileIconKind = entry.name === '.git' ? 'folder-git' : 'folder';
    return { kind, colorClass: COLOR_MAP[kind] };
  }
  if (entry.isSymlink) {
    return { kind: 'symlink', colorClass: COLOR_MAP.symlink };
  }

  const lower = entry.name.toLowerCase();
  if (SPECIAL_FILES[lower]) {
    const kind = SPECIAL_FILES[lower];
    return { kind, colorClass: COLOR_MAP[kind] };
  }
  if (lower.startsWith('.env.')) {
    return { kind: 'key', colorClass: COLOR_MAP.key };
  }
  if (lower.startsWith('dockerfile.')) {
    return { kind: 'docker', colorClass: COLOR_MAP.docker };
  }

  const dot = lower.lastIndexOf('.');
  if (dot > 0 && dot < lower.length - 1) {
    const ext = lower.slice(dot + 1);
    const kind = EXT_MAP[ext];
    if (kind) {
      return { kind, colorClass: COLOR_MAP[kind] };
    }
  }

  // Executable bit set on regular file without known extension
  if (entry.mode && (entry.mode & 0o111) !== 0) {
    return { kind: 'executable', colorClass: COLOR_MAP.executable };
  }

  return { kind: 'default', colorClass: COLOR_MAP.default };
}
