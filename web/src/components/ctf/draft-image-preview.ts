export type ImagePreviewState = {
  label: string;
  status: "loading" | "ready" | "error";
  url: string;
  error: string;
};

export function createImagePreview(onChange: (state: ImagePreviewState | null) => void) {
  let state: ImagePreviewState | null = null;
  let sequence = 0;
  let alive = true;

  function release() {
    if (state?.url) URL.revokeObjectURL(state.url);
  }

  function update(next: ImagePreviewState | null) {
    state = next;
    onChange(next);
  }

  return {
    async open(label: string, load: () => Promise<Blob>) {
      if (!alive) return;
      const request = ++sequence;
      release();
      update({ label, status: "loading", url: "", error: "" });
      try {
        const blob = await load();
        if (!alive || request !== sequence) return;
        update({ label, status: "loading", url: URL.createObjectURL(blob), error: "" });
      } catch (err) {
        if (!alive || request !== sequence) return;
        update({
          label,
          status: "error",
          url: "",
          error: err instanceof Error && err.message ? err.message : "读取图片失败，请关闭后重试。",
        });
      }
    },
    loaded(url: string) {
      if (alive && state?.url === url && url) update({ ...state, status: "ready" });
    },
    failed(url: string) {
      if (!alive || state?.url !== url || !url) return;
      release();
      update({ ...state, status: "error", url: "", error: "图片无法解码，请关闭后重试或重新上传。" });
    },
    close() {
      if (!alive) return;
      ++sequence;
      release();
      update(null);
    },
    dispose() {
      alive = false;
      ++sequence;
      release();
      state = null;
    },
  };
}
