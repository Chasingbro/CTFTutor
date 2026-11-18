import { createImagePreview } from "./draft-image-preview.ts";
import assert from "node:assert/strict";
import test from "node:test";

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
}

function setup() {
  let state = null;
  const preview = createImagePreview((next) => {
    state = next;
  });
  return { preview, state: () => state };
}

test("opens with loading feedback before the authenticated blob arrives", async () => {
  const { preview, state } = setup();
  const request = deferred();
  const pending = preview.open("图片 1", () => request.promise);
  assert.equal(state()?.status, "loading");
  assert.equal(state()?.label, "图片 1");
  request.resolve(new Blob(["image"]));
  await pending;
  const url = state().url;
  assert.equal(await fetch(url).then((r) => r.text()), "image");
  assert.equal(state().status, "loading");
  preview.loaded(url);
  assert.equal(state().status, "ready");
  preview.close();
  assert.equal(state(), null);
  await assert.rejects(fetch(url));
});

test("reports fetch and image decode failures inside the preview", async () => {
  const { preview, state } = setup();
  await preview.open("图片 1", async () => {
    throw new Error("denied");
  });
  assert.equal(state().status, "error");
  assert.match(state().error, /denied/);
  await preview.open("图片 2", async () => new Blob(["broken"]));
  const url = state().url;
  preview.failed(url);
  assert.equal(state().status, "error");
  assert.ok(state().error);
  await assert.rejects(fetch(url));
  preview.close();
});

test("switching images revokes the previous URL and ignores stale load events", async () => {
  const { preview, state } = setup();
  await preview.open("图片 1", async () => new Blob(["first"]));
  const oldUrl = state().url;
  const request = deferred();
  const pending = preview.open("图片 2", () => request.promise);
  await assert.rejects(fetch(oldUrl));
  preview.loaded(oldUrl);
  preview.failed(oldUrl);
  assert.equal(state().status, "loading");
  assert.equal(state().label, "图片 2");
  request.resolve(new Blob(["second"]));
  await pending;
  assert.equal(await fetch(state().url).then((r) => r.text()), "second");
  preview.dispose();
});

test("out of order responses cannot replace the selected image", async () => {
  const { preview, state } = setup();
  const first = deferred();
  const pending = preview.open("图片 1", () => first.promise);
  await preview.open("图片 2", async () => new Blob(["second"]));
  const url = state().url;
  first.resolve(new Blob(["first"]));
  await pending;
  assert.equal(state().label, "图片 2");
  assert.equal(state().url, url);
  preview.dispose();
  await assert.rejects(fetch(url));
});

test("close invalidates pending success and failure without reopening", async () => {
  for (const failure of [false, true]) {
    const { preview, state } = setup();
    const request = deferred();
    const pending = preview.open("图片 1", () => request.promise);
    preview.close();
    if (failure) request.reject(new Error("late failure"));
    else request.resolve(new Blob(["late image"]));
    await pending;
    assert.equal(state(), null);
  }
});

test("unmount revokes URLs and prevents late state changes or new requests", async () => {
  const { preview, state } = setup();
  await preview.open("图片 1", async () => new Blob(["first"]));
  const url = state().url;
  preview.dispose();
  await assert.rejects(fetch(url));
  const afterDispose = state();
  let requested = false;
  await preview.open("图片 2", async () => {
    requested = true;
    return new Blob();
  });
  assert.equal(requested, false);
  assert.equal(state(), afterDispose);
  const next = setup();
  const request = deferred();
  const pending = next.preview.open("图片 3", () => request.promise);
  next.preview.dispose();
  const beforeResponse = next.state();
  request.resolve(new Blob(["late"]));
  await pending;
  assert.equal(next.state(), beforeResponse);
});
