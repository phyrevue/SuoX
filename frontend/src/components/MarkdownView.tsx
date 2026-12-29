import React, { useEffect, useMemo, useState } from 'react';
import ReactMarkdown, { type Components } from 'react-markdown';
import remarkGfm from 'remark-gfm';
import remarkFrontmatter from 'remark-frontmatter';
import remarkMath from 'remark-math';
import rehypeKatex from 'rehype-katex';
import rehypeHighlight from 'rehype-highlight';
import 'katex/dist/katex.min.css';
import { Check, ChevronDown, ChevronRight, Copy, ExternalLink, Image as ImageIcon } from 'lucide-react';
import { api } from '../api/bridge';
import {
  extractFrontmatter,
  isExternalHttpUrl,
  isRelativeAssetUrl,
  resolveRelativeDocumentPath,
  sanitizeMarkdownUrl,
} from '../utils/liveViewMarkdown';
import { useI18n } from '../i18n';

const MAX_ASSET_CACHE = 48;
const assetBlobUrlCache = new Map<string, string>();

function cacheAssetBlobUrl(key: string, mimeType: string, base64: string): string {
  const existing = assetBlobUrlCache.get(key);
  if (existing) {
    assetBlobUrlCache.delete(key);
    assetBlobUrlCache.set(key, existing);
    return existing;
  }
  const binary = atob(base64);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i);
  }
  const url = URL.createObjectURL(new Blob([bytes], { type: mimeType }));
  assetBlobUrlCache.set(key, url);
  if (assetBlobUrlCache.size > MAX_ASSET_CACHE) {
    const oldestKey = assetBlobUrlCache.keys().next().value;
    if (oldestKey !== undefined) {
      const oldestUrl = assetBlobUrlCache.get(oldestKey);
      assetBlobUrlCache.delete(oldestKey);
      if (oldestUrl) URL.revokeObjectURL(oldestUrl);
    }
  }
  return url;
}

function slugifyHeading(text: string): string {
  return text
    .toLowerCase()
    .trim()
    .replace(/[^\p{L}\p{N}\s-]/gu, '')
    .replace(/\s+/g, '-');
}

function extractNodeText(node: React.ReactNode): string {
  if (typeof node === 'string' || typeof node === 'number') return String(node);
  if (Array.isArray(node)) return node.map(extractNodeText).join('');
  if (React.isValidElement<{ children?: React.ReactNode }>(node)) {
    return extractNodeText(node.props.children);
  }
  return '';
}

const RemoteMarkdownImage: React.FC<{
  endpointId: string;
  baseFilePath: string;
  src: string;
  alt?: string;
}> = React.memo(({ endpointId, baseFilePath, src, alt }) => {
  const { t } = useI18n();
  const [blobUrl, setBlobUrl] = useState<string>('');
  const [errMsg, setErrMsg] = useState<string>('');

  const cacheKey = `${endpointId}\0${baseFilePath}\0${src}`;

  useEffect(() => {
    let cancelled = false;
    const cached = assetBlobUrlCache.get(cacheKey);
    if (cached) {
      setBlobUrl(cached);
      setErrMsg('');
      return;
    }
    setBlobUrl('');
    setErrMsg('');
    void api
      .readFileAsset(endpointId, baseFilePath, src)
      .then((res) => {
        if (cancelled) return;
        const url = cacheAssetBlobUrl(cacheKey, res.mimeType, res.dataBase64);
        setBlobUrl(url);
      })
      .catch((err) => {
        if (cancelled) return;
        setErrMsg(String(err));
      });
    return () => {
      cancelled = true;
    };
  }, [baseFilePath, cacheKey, endpointId, src]);

  if (blobUrl) {
    return (
      <img
        src={blobUrl}
        alt={alt ?? ''}
        loading="lazy"
        className="max-w-full h-auto rounded-md border border-[var(--border-subtle)] my-2"
      />
    );
  }

  return (
    <span className="inline-flex items-center gap-1.5 px-2 py-1 my-1 rounded-md bg-[var(--bg-surface)] border border-[var(--border-subtle)] text-[11px] text-[var(--text-muted)] font-mono">
      <ImageIcon className="w-3.5 h-3.5 shrink-0" />
      <span className="truncate max-w-[320px]" title={errMsg || src}>
        {errMsg ? `${alt || src} (${t('liveViewImageFailed')})` : alt || src}
      </span>
    </span>
  );
});
RemoteMarkdownImage.displayName = 'RemoteMarkdownImage';

const CodeBlock: React.FC<{
  children?: React.ReactNode;
  onCopyCode: (text: string) => Promise<void>;
}> = ({ children, onCopyCode }) => {
  const { t } = useI18n();
  const [copied, setCopied] = useState(false);

  const codeEl = React.isValidElement<{ className?: string; children?: React.ReactNode }>(children)
    ? children
    : null;
  const className = codeEl?.props.className ?? '';
  const langMatch = className.match(/language-([a-zA-Z0-9_+-]+)/);
  const lang = langMatch ? langMatch[1] : '';
  const codeText = useMemo(() => extractNodeText(codeEl ? codeEl.props.children : children).replace(/\n$/, ''), [children, codeEl]);

  const handleCopy = async () => {
    await onCopyCode(codeText);
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1500);
  };

  return (
    <div className="lv-code-block">
      <div className="lv-code-header select-none">
        <span className="font-mono text-[10.5px] text-[var(--text-muted)]">{lang || 'text'}</span>
        <button
          type="button"
          onClick={() => void handleCopy()}
          className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded text-[10.5px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors"
        >
          {copied ? <Check className="w-3 h-3 text-[var(--status-ok)]" /> : <Copy className="w-3 h-3" />}
          <span>{copied ? t('liveViewCopied') : t('liveViewCopyCode')}</span>
        </button>
      </div>
      <pre>{children}</pre>
    </div>
  );
};

interface MarkdownViewProps {
  content: string;
  endpointId: string;
  filePath: string;
  scrollContainerRef: React.RefObject<HTMLDivElement | null>;
  onOpenRelativeDoc: (targetPath: string) => void;
  onCopyText: (text: string) => Promise<void>;
}

const REMARK_PLUGINS = [remarkGfm, remarkFrontmatter, remarkMath];
const REHYPE_PLUGINS: NonNullable<React.ComponentProps<typeof ReactMarkdown>['rehypePlugins']> = [
  [rehypeKatex, { trust: false, strict: false, maxExpand: 1000, maxSize: 20 }],
  [rehypeHighlight, { detect: true, ignoreMissing: true }],
];

export const MarkdownView: React.FC<MarkdownViewProps> = React.memo(({
  content,
  endpointId,
  filePath,
  scrollContainerRef,
  onOpenRelativeDoc,
  onCopyText,
}) => {
  const { t } = useI18n();
  const [fmOpen, setFmOpen] = useState(false);

  const { entries: frontmatter, body } = useMemo(() => extractFrontmatter(content), [content]);

  const components = useMemo<Components>(() => {
    const makeHeading =
      (Tag: 'h1' | 'h2' | 'h3' | 'h4' | 'h5' | 'h6'): React.FC<React.HTMLAttributes<HTMLHeadingElement>> =>
      ({ children, ...rest }) => {
        const id = slugifyHeading(extractNodeText(children));
        return (
          <Tag id={id || undefined} {...rest}>
            {children}
          </Tag>
        );
      };

    return {
      h1: makeHeading('h1'),
      h2: makeHeading('h2'),
      h3: makeHeading('h3'),
      h4: makeHeading('h4'),
      h5: makeHeading('h5'),
      h6: makeHeading('h6'),
      pre: ({ children }) => <CodeBlock onCopyCode={onCopyText}>{children}</CodeBlock>,
      table: ({ children, ...rest }) => (
        <div className="lv-table-wrap">
          <table {...rest}>{children}</table>
        </div>
      ),
      a: ({ href, children, ...rest }) => {
        const safeHref = sanitizeMarkdownUrl(href ?? '');
        if (!safeHref) {
          return <span>{children}</span>;
        }
        return (
          <a
            {...rest}
            href={safeHref}
            onClick={(e) => {
              e.preventDefault();
              if (safeHref.startsWith('#')) {
                const targetId = decodeURIComponent(safeHref.slice(1));
                const root = scrollContainerRef.current;
                if (root && targetId) {
                  const target = root.querySelector(`[id="${CSS.escape(targetId)}"]`);
                  target?.scrollIntoView({ behavior: 'smooth', block: 'start' });
                }
                return;
              }
              if (isExternalHttpUrl(safeHref)) {
                void api.openExternalURL(safeHref);
                return;
              }
              const resolved = resolveRelativeDocumentPath(filePath, safeHref);
              if (resolved) {
                onOpenRelativeDoc(resolved);
              }
            }}
          >
            {children}
          </a>
        );
      },
      img: ({ src, alt }) => {
        const safeSrc = sanitizeMarkdownUrl(src ?? '');
        if (!safeSrc) return null;
        if (isRelativeAssetUrl(safeSrc)) {
          return (
            <RemoteMarkdownImage
              endpointId={endpointId}
              baseFilePath={filePath}
              src={safeSrc}
              alt={alt}
            />
          );
        }
        if (isExternalHttpUrl(safeSrc)) {
          return (
            <button
              type="button"
              onClick={() => void api.openExternalURL(safeSrc)}
              className="inline-flex items-center gap-1.5 px-2 py-1 my-1 rounded-md bg-[var(--bg-surface)] border border-[var(--border-subtle)] hover:border-[var(--border-strong)] text-[11px] text-[var(--text-secondary)] font-mono"
              title={safeSrc}
            >
              <ExternalLink className="w-3 h-3 text-[var(--text-muted)] shrink-0" />
              <span className="truncate max-w-[300px]">{alt || t('liveViewExternalImage')}</span>
            </button>
          );
        }
        return null;
      },
    };
  }, [endpointId, filePath, onCopyText, onOpenRelativeDoc, scrollContainerRef, t]);

  return (
    <div className="suox-markdown">
      {frontmatter.length > 0 && (
        <div className="mb-4 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-surface)] overflow-hidden text-xs">
          <button
            type="button"
            onClick={() => setFmOpen((v) => !v)}
            className="w-full px-3 py-1.5 flex items-center gap-1.5 text-[11px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] select-none"
          >
            {fmOpen ? <ChevronDown className="w-3.5 h-3.5" /> : <ChevronRight className="w-3.5 h-3.5" />}
            <span>{t('liveViewFrontmatter')}</span>
            <span className="font-mono text-[10px] opacity-70">({frontmatter.length})</span>
          </button>
          {fmOpen && (
            <div className="px-3 pb-2.5 pt-1 border-t border-[var(--border-subtle)] grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-[11px]">
              {frontmatter.map((item) => (
                <React.Fragment key={item.key}>
                  <span className="font-mono text-[var(--text-muted)]">{item.key}</span>
                  <span className="text-[var(--text-secondary)] break-words">{item.value}</span>
                </React.Fragment>
              ))}
            </div>
          )}
        </div>
      )}

      <ReactMarkdown
        skipHtml
        urlTransform={sanitizeMarkdownUrl}
        remarkPlugins={REMARK_PLUGINS}
        rehypePlugins={REHYPE_PLUGINS}
        components={components}
      >
        {body}
      </ReactMarkdown>
    </div>
  );
});
MarkdownView.displayName = 'MarkdownView';
