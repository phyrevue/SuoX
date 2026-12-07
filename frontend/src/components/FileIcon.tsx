import React from 'react';
import {
  Container,
  Cpu,
  Database,
  File,
  FileArchive,
  FileAudio,
  FileCode2,
  FileCog,
  FileImage,
  FileJson,
  FileKey2,
  FileSliders,
  FileSpreadsheet,
  FileTerminal,
  FileText,
  FileVideo,
  Folder,
  FolderGit2,
  Hammer,
  Link2,
  ScrollText,
} from 'lucide-react';
import type { Entry } from '../types/models';
import { classifyFileIcon } from '../utils/fileIcon';

interface FileIconProps {
  entry: Entry;
  className?: string;
}

export const FileIcon: React.FC<FileIconProps> = React.memo(({ entry, className = 'w-3.5 h-3.5 shrink-0' }) => {
  const { kind, colorClass } = classifyFileIcon(entry);
  const cls = `${className} ${colorClass}`;

  switch (kind) {
    case 'folder':
      return <Folder className={cls} />;
    case 'folder-git':
      return <FolderGit2 className={cls} />;
    case 'symlink':
      return <Link2 className={cls} />;
    case 'code-py':
    case 'code-js':
    case 'code-ts':
    case 'code-go':
    case 'code-rust':
    case 'code-c':
    case 'code-web':
    case 'code-generic':
      return <FileCode2 className={cls} />;
    case 'shell':
    case 'executable':
      return <FileTerminal className={cls} />;
    case 'json':
      return <FileJson className={cls} />;
    case 'config':
      return <FileSliders className={cls} />;
    case 'markdown':
    case 'pdf':
    case 'text':
      return <FileText className={cls} />;
    case 'log':
      return <ScrollText className={cls} />;
    case 'spreadsheet':
      return <FileSpreadsheet className={cls} />;
    case 'database':
      return <Database className={cls} />;
    case 'model':
      return <Cpu className={cls} />;
    case 'image':
      return <FileImage className={cls} />;
    case 'audio':
      return <FileAudio className={cls} />;
    case 'video':
      return <FileVideo className={cls} />;
    case 'archive':
      return <FileArchive className={cls} />;
    case 'key':
      return <FileKey2 className={cls} />;
    case 'docker':
      return <Container className={cls} />;
    case 'build':
      return <Hammer className={cls} />;
    case 'binary':
      return <FileCog className={cls} />;
    default:
      return <File className={cls} />;
  }
});
FileIcon.displayName = 'FileIcon';
