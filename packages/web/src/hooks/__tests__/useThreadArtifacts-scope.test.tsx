import { act } from 'react';
import { createRoot } from 'react-dom/client';
import { expect, it, vi } from 'vitest';

const data = vi.hoisted(() => ({ apiFetch: vi.fn(), messages: [] as unknown[] }));
vi.mock('@/utils/api-client', () => ({ apiFetch: data.apiFetch }));
vi.mock('../useThreadScopedSelectors', () => ({
  useThreadMessages: () => data.messages,
  useThreadLiveness: () => ({ hasActive: false }),
}));

import { useThreadArtifacts, useWorksSourceRefresh } from '../useThreadArtifacts';

it('never exposes the previous scope total, including the render before the new effect starts', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  const host = document.createElement('div');
  const root = createRoot(host);
  const renders: Array<{ id: string; total: number | null }> = [];
  data.apiFetch.mockResolvedValue(
    Response.json({ artifacts: [], total: 4, complete: true, workLineage: 'resolved', view: 'works' }),
  );
  function Reader({ id }: { id: string }) {
    const result = useThreadArtifacts(id, 'works');
    renders.push({ id, total: result.total });
    return null;
  }
  try {
    await act(async () => root.render(<Reader id="a" />));
    expect(renders.at(-1)).toEqual({ id: 'a', total: 4 });
    data.apiFetch.mockImplementation(() => new Promise<Response>(() => {}));
    await act(async () => root.render(<Reader id="b" />));
    expect(renders.filter((render) => render.id === 'b').every((render) => render.total === null)).toBe(true);
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it('withdraws coverage on failure and does not revive it while a retry is pending', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  data.apiFetch.mockReset();
  data.apiFetch.mockResolvedValue(
    Response.json({ artifacts: [], total: 4, complete: true, workLineage: 'resolved', view: 'works' }),
  );
  const root = createRoot(document.createElement('div'));
  let latest: ReturnType<typeof useThreadArtifacts>;
  function Reader() {
    latest = useThreadArtifacts('a', 'works');
    return null;
  }
  try {
    await act(async () => root.render(<Reader />));
    expect(latest!.total).toBe(4);
    data.apiFetch.mockResolvedValue(new Response('', { status: 503 }));
    await act(async () => {
      void latest!.refetch();
    });
    expect(latest!.error).toBe(true);
    data.apiFetch.mockImplementation(() => new Promise<Response>(() => {}));
    await act(async () => {
      void latest!.refetch();
    });
    expect(latest!.loading).toBe(true);
    expect(latest!.total).toBeNull();
    expect(latest!.complete).toBe(false);
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});

it('skips stable history during streaming but detects same-size works edits and completion', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  const root = createRoot(document.createElement('div'));
  const refetch = vi.fn();
  const serialize = vi.fn(() => ({}));
  const history = { id: 'old', timestamp: 0, extra: { rich: { toJSON: serialize } } };
  function Reader({ id }: { id: string }) {
    useWorksSourceRefresh(id, true, refetch);
    return null;
  }
  async function render(text: string, title: string, url: string, isStreaming = true, timestamp = 1, id = 'a') {
    data.messages = [
      history,
      {
        id: 'live',
        timestamp,
        isStreaming,
        extra: { rich: { blocks: [{ title }] } },
        contentBlocks: [
          { type: 'text', text },
          { type: 'image', url },
        ],
      },
    ];
    await act(async () => root.render(<Reader id={id} />));
  }
  try {
    await render('a', 'one', 'first');
    serialize.mockClear();
    await render('ab', 'one', 'first');
    expect(refetch).not.toHaveBeenCalled();
    expect(serialize).not.toHaveBeenCalled();
    await render('ab', 'two', 'first');
    expect(refetch).toHaveBeenCalledTimes(1);
    await render('ab', 'two', 'second');
    expect(refetch).toHaveBeenCalledTimes(2);
    await render('ab', 'two', 'second', false);
    await render('ab', 'two', 'second', false, 2);
    expect(refetch).toHaveBeenCalledTimes(4);
    await render('ab', 'other', 'third', false, 3, 'b');
    expect(refetch).toHaveBeenCalledTimes(4);
    await act(async () => window.dispatchEvent(new Event('cat-cafe:entrusted-work-projection-invalidated')));
    expect(refetch).toHaveBeenCalledTimes(5);
  } finally {
    act(() => root.unmount());
    data.messages = [];
    vi.unstubAllGlobals();
  }
});
