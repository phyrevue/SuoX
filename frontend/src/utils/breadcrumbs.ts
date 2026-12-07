export interface BreadcrumbItem {
  label: string;
  fullPath: string;
}

export interface CollapsedBreadcrumbs {
  leading: BreadcrumbItem[];
  collapsed: BreadcrumbItem[];
  trailing: BreadcrumbItem[];
}

export function buildBreadcrumbs(tabPath: string): BreadcrumbItem[] {
  const parts = tabPath.split('/').filter(Boolean);
  const crumbs: BreadcrumbItem[] = [{ label: '/', fullPath: '/' }];
  let acc = '';
  for (const part of parts) {
    acc += '/' + part;
    crumbs.push({ label: part, fullPath: acc });
  }
  return crumbs;
}

function estimateCrumbWidth(label: string): number {
  return Math.max(18, Math.ceil(label.length * 7.4) + 12);
}

const CHEVRON_WIDTH = 14;
const ELLIPSIS_WIDTH = 26;
const CLICK_PADDING_RESERVE = 24;

export function collapseBreadcrumbs(
  crumbs: BreadcrumbItem[],
  availableWidth: number,
): CollapsedBreadcrumbs {
  if (crumbs.length <= 2 || availableWidth <= 0) {
    return { leading: crumbs, collapsed: [], trailing: [] };
  }

  const budget = Math.max(100, availableWidth - CLICK_PADDING_RESERVE);
  let fullWidth = 0;
  for (let i = 0; i < crumbs.length; i++) {
    if (i > 0) fullWidth += CHEVRON_WIDTH;
    fullWidth += estimateCrumbWidth(crumbs[i].label);
  }
  if (fullWidth <= budget) {
    return { leading: crumbs, collapsed: [], trailing: [] };
  }

  // Keep root `/` + `…` + as many trailing segments as fit (always at least the last segment).
  const rootWidth = estimateCrumbWidth(crumbs[0].label);
  let used = rootWidth + CHEVRON_WIDTH + ELLIPSIS_WIDTH;
  let firstTrailing = crumbs.length - 1;

  // Always include the current (last) directory segment.
  used += CHEVRON_WIDTH + estimateCrumbWidth(crumbs[firstTrailing].label);

  for (let i = crumbs.length - 2; i >= 1; i--) {
    const segWidth = CHEVRON_WIDTH + estimateCrumbWidth(crumbs[i].label);
    if (used + segWidth <= budget) {
      used += segWidth;
      firstTrailing = i;
    } else {
      break;
    }
  }

  if (firstTrailing <= 1) {
    return { leading: crumbs, collapsed: [], trailing: [] };
  }

  return {
    leading: [crumbs[0]],
    collapsed: crumbs.slice(1, firstTrailing),
    trailing: crumbs.slice(firstTrailing),
  };
}
