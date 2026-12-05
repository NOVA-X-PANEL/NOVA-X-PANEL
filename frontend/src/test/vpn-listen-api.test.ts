import { describe, expect, it } from 'vitest';

import { isValidListenAddress, listenModeFor } from '@/pages/inbounds/vpn/api';

/*
 * Feature A helpers: the listen mode is derived from the stored
 * remoteHost (empty = Automatic), and the custom address validator
 * mirrors the Xray form's share-address rules.
 */
describe('listenModeFor', () => {
  it('treats an empty or missing remoteHost as automatic', () => {
    expect(listenModeFor('')).toBe('auto');
    expect(listenModeFor('   ')).toBe('auto');
    expect(listenModeFor(undefined)).toBe('auto');
    expect(listenModeFor(null)).toBe('auto');
  });

  it('treats any stored address as custom', () => {
    expect(listenModeFor('vpn.example.com')).toBe('custom');
    expect(listenModeFor('203.0.113.7')).toBe('custom');
  });
});

describe('isValidListenAddress', () => {
  it('accepts bare IPs and hostnames (and empty = automatic)', () => {
    for (const ok of ['', '203.0.113.7', 'vpn.example.com', 'a-b.c-d.example.org', '[2001:db8::1]', '2001:db8::1']) {
      expect(isValidListenAddress(ok), ok).toBe(true);
    }
  });

  it('rejects schemes, ports, paths and credentials', () => {
    for (const bad of [
      'https://vpn.example.com',
      '//vpn.example.com',
      'vpn.example.com:1194',
      'vpn.example.com/path',
      'user@vpn.example.com',
      'vpn example.com',
      '[2001:db8::1',
    ]) {
      expect(isValidListenAddress(bad), bad).toBe(false);
    }
  });
});
