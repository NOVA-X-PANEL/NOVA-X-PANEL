import type { BulkDeleteSelection, DBInboundRecord } from './types';

/**
 * Composite row key for the unified inbound list. Xray inbound ids and
 * VPN registry ids are separate sequences that overlap numerically, so
 * a bare id would let a selection made on one family silently target a
 * row of the other. Every selection state in the list is keyed by this
 * composite instead.
 */
export function inboundRowKey(record: DBInboundRecord): string {
  return record.vpnKind ? `vpn:${record.vpnKind}:${record.id}` : `xray:${record.id}`;
}

/** Splits the selected composite keys back into per-family targets. */
export function buildBulkDeleteSelection(
  rows: DBInboundRecord[],
  selectedKeys: string[],
): BulkDeleteSelection {
  const wanted = new Set(selectedKeys);
  const selection: BulkDeleteSelection = { xrayIds: [], vpnRows: [] };
  for (const row of rows) {
    if (!wanted.has(inboundRowKey(row))) continue;
    if (row.vpnKind) {
      selection.vpnRows.push({ kind: row.vpnKind, id: row.id, isDefault: !!row.vpnIsDefault });
    } else {
      selection.xrayIds.push(row.id);
    }
  }
  return selection;
}
