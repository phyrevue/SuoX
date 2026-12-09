export interface LiveViewTextState {
  text: string;
  pendingCR: boolean;
  truncated: boolean;
}

/**
 * Normalizes CRLF (\r\n) and standalone CR (\r, e.g. tqdm progress updates)
 * into LF (\n) so HTML <pre> breaks lines identically to desktop text editors,
 * without doubling line breaks when CRLF splits across incremental polls.
 */
export function normalizeLiveViewChunk(
  raw: string,
  prevPendingCR: boolean,
): { text: string; pendingCR: boolean } {
  if (raw.length === 0) {
    return { text: '', pendingCR: prevPendingCR };
  }
  const slice = prevPendingCR && raw.charCodeAt(0) === 0x0a ? raw.slice(1) : raw;
  const pendingCR = raw.charCodeAt(raw.length - 1) === 0x0d;
  const text = slice.replace(/\r\n|\r/g, '\n');
  return { text, pendingCR };
}

export function applyLiveViewChunk(
  prev: LiveViewTextState,
  rawChunk: string,
  reset: boolean,
  chunkTruncated: boolean,
  maxChars: number,
): LiveViewTextState {
  if (reset) {
    const { text, pendingCR } = normalizeLiveViewChunk(rawChunk, false);
    return trimLiveViewState({ text, pendingCR, truncated: chunkTruncated }, maxChars);
  }
  if (rawChunk.length === 0) {
    return prev;
  }
  const { text: delta, pendingCR } = normalizeLiveViewChunk(rawChunk, prev.pendingCR);
  return trimLiveViewState(
    {
      text: prev.text + delta,
      pendingCR,
      truncated: prev.truncated || chunkTruncated,
    },
    maxChars,
  );
}

function trimLiveViewState(state: LiveViewTextState, maxChars: number): LiveViewTextState {
  if (state.text.length <= maxChars) {
    return state;
  }
  const cut = state.text.indexOf('\n', state.text.length - maxChars);
  const text = cut >= 0 ? state.text.slice(cut + 1) : state.text.slice(state.text.length - maxChars);
  return {
    text,
    pendingCR: state.pendingCR,
    truncated: true,
  };
}
