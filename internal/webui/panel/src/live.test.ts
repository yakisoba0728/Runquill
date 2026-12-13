import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { onUnauthorized } from "./api";
import { createLive } from "./live";

class FakeEventSource extends EventTarget {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 2;
  static last: FakeEventSource;
  static all: FakeEventSource[] = [];
  readyState = 0;
  constructor(public url: string) {
    super();
    FakeEventSource.last = this;
    FakeEventSource.all.push(this);
  }
  close() {
    this.readyState = 2;
  }
  opened() {
    this.readyState = 1;
    this.dispatchEvent(new Event("open"));
  }
  failed() {
    this.readyState = 0;
    this.dispatchEvent(new Event("error"));
  }
  send(data: unknown) {
    this.dispatchEvent(new MessageEvent("snapshot", { data: JSON.stringify(data) }));
  }
}

let hidden = false;
let fetchStatus = 200;

beforeEach(() => {
  vi.useFakeTimers();
  hidden = false;
  fetchStatus = 200;
  FakeEventSource.all = [];
  vi.stubGlobal("EventSource", FakeEventSource);
  vi.stubGlobal("fetch", vi.fn(async () => (fetchStatus === 0
    ? Promise.reject(new TypeError("offline"))
    : new Response(JSON.stringify({ sampled_at: "now" }), { status: fetchStatus }))));
  Object.defineProperty(document, "hidden", { configurable: true, get: () => hidden });
});

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe("live", () => {
  it("goes live on the stream and keeps the snapshot", () => {
    const live = createLive();
    live.start();
    expect(live.get().connection).toBe("connecting");
    FakeEventSource.last.opened();
    FakeEventSource.last.send({ sampled_at: "a" });
    expect(live.get()).toMatchObject({ connection: "live", snapshot: { sampled_at: "a" } });
    live.stop();
  });

  it("reopens a stream that delivers nothing for a minute", async () => {
    const live = createLive();
    live.start();
    const stream = FakeEventSource.last;
    stream.opened();
    await vi.advanceTimersByTimeAsync(50000);
    stream.send({ sampled_at: "a" }); // each snapshot restarts the minute
    await vi.advanceTimersByTimeAsync(50000);
    expect(FakeEventSource.all).toHaveLength(1);
    await vi.advanceTimersByTimeAsync(10000);
    expect(stream.readyState).toBe(2);
    expect(FakeEventSource.all).toHaveLength(2);
    expect(live.get()).toMatchObject({ connection: "reconnecting", snapshot: { sampled_at: "a" } });
    FakeEventSource.last.opened();
    expect(live.get().connection).toBe("live");
    live.stop();
  });

  it("reports the end of an open stream once, so the role is read again", async () => {
    const ended = vi.fn();
    const live = createLive();
    live.start({ onStreamEnd: ended });
    const stream = FakeEventSource.last;
    stream.failed(); // never opened: no end to report
    expect(ended).not.toHaveBeenCalled();
    stream.opened();
    stream.failed(); // the server ended it, EventSource reconnects
    stream.failed();
    expect(ended).toHaveBeenCalledTimes(1);
    stream.opened();
    stream.failed();
    expect(ended).toHaveBeenCalledTimes(2);
    live.stop();
  });

  it("stays quiet for a reconnect within 4s, says reconnecting after 4s and polls after 10s", async () => {
    const live = createLive();
    live.start();
    const stream = FakeEventSource.last;
    stream.opened();
    stream.failed();
    await vi.advanceTimersByTimeAsync(3900);
    expect(live.get().connection).toBe("live");
    stream.failed(); // a second failed retry does not restart the deadline
    await vi.advanceTimersByTimeAsync(200);
    expect(live.get().connection).toBe("reconnecting");
    await vi.advanceTimersByTimeAsync(6000);
    expect(live.get().connection).toBe("polling");
    expect(stream.readyState).toBe(2);
    live.stop();
  });

  it("backs off while polling fails, then retries the stream after 60s", async () => {
    const live = createLive();
    live.start();
    const first = FakeEventSource.last;
    fetchStatus = 0;
    first.readyState = 2;
    first.dispatchEvent(new Event("error")); // closed: fall back at once
    await vi.advanceTimersByTimeAsync(0);
    expect(live.get().connection).toBe("lost");
    expect(live.get().retryAt - Date.now()).toBe(6000); // 3s × 2¹
    await vi.advanceTimersByTimeAsync(6000);
    expect(live.get().retryAt - Date.now()).toBe(12000);
    fetchStatus = 200;
    await vi.advanceTimersByTimeAsync(12000);
    expect(live.get()).toMatchObject({ connection: "polling", retryAt: 0 });
    await vi.advanceTimersByTimeAsync(60000);
    expect(FakeEventSource.last).not.toBe(first); // stream tried again after a good poll
    expect(live.get().connection).toBe("connecting");
    live.stop();
  });

  it("drops the connection while hidden and reconnects when shown", () => {
    const live = createLive();
    live.start();
    const stream = FakeEventSource.last;
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    expect(live.get().connection).toBe("hidden");
    expect(stream.readyState).toBe(2);
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    expect(FakeEventSource.last).not.toBe(stream);
    live.stop();
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    expect(live.get().connection).toBe("connecting"); // stopped: no longer reacts
  });

  it("abandons a poll still running when the tab hides, so showing it again opens one stream", async () => {
    const live = createLive();
    live.start();
    const first = FakeEventSource.last;
    first.readyState = 2;
    first.dispatchEvent(new Event("error")); // closed: poll every 3s, try the stream again after 60s
    await vi.advanceTimersByTimeAsync(58000);
    expect(live.get().connection).toBe("polling");
    let answer: (response: Response) => void = () => {};
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((resolve) => (answer = resolve))));
    await vi.advanceTimersByTimeAsync(2000); // the poll at 60s waits for /snapshot
    expect(fetch).toHaveBeenCalledOnce();
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    const second = FakeEventSource.last;
    expect(second).not.toBe(first);
    answer(new Response(JSON.stringify({ sampled_at: "late" })));
    await vi.advanceTimersByTimeAsync(0);
    expect(FakeEventSource.last).toBe(second); // no third stream left open beside it
    expect(FakeEventSource.all.filter((stream) => stream.readyState !== 2)).toEqual([second]);
    expect(live.get().snapshot?.sampled_at).not.toBe("late");
    live.stop();
    expect(FakeEventSource.all.every((stream) => stream.readyState === 2)).toBe(true);
  });

  it("ignores events from a stream it has replaced", () => {
    const live = createLive();
    live.start();
    const first = FakeEventSource.last;
    first.opened();
    first.send({ sampled_at: "a" });
    hidden = true;
    document.dispatchEvent(new Event("visibilitychange"));
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    first.send({ sampled_at: "stale" });
    first.dispatchEvent(new Event("open"));
    expect(live.get()).toMatchObject({ connection: "connecting", snapshot: { sampled_at: "a" } });
    live.stop();
  });

  it("ends the session when /snapshot answers 401", async () => {
    const ended = vi.fn();
    onUnauthorized(ended);
    vi.stubGlobal("EventSource", undefined);
    fetchStatus = 401;
    const live = createLive();
    live.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(ended).toHaveBeenCalledOnce();
    await vi.advanceTimersByTimeAsync(60000);
    expect(fetch).toHaveBeenCalledOnce();
  });

  it("shows a sample snapshot without connecting", () => {
    const live = createLive();
    live.sample({ sampled_at: "s" });
    expect(live.get()).toMatchObject({ connection: "sample", snapshot: { sampled_at: "s" } });
    expect(fetch).not.toHaveBeenCalled();
  });
});
