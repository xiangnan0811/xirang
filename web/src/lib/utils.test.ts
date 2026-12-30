import { afterEach, describe, expect, it, vi } from "vitest";
import i18n from "@/i18n";
import { getErrorMessage } from "./utils";

describe("getErrorMessage", () => {
  const originalLanguage = i18n.language;
  const originalOnLine = Object.getOwnPropertyDescriptor(navigator, "onLine");

  afterEach(async () => {
    vi.unstubAllGlobals();
    if (originalOnLine) {
      Object.defineProperty(navigator, "onLine", originalOnLine);
    }
    if (i18n.language !== originalLanguage) {
      await i18n.changeLanguage(originalLanguage);
    }
  });

  it("优先返回 Error.detail.error 中的后端错误信息", () => {
    const error = Object.assign(new Error("请求失败：400"), {
      detail: { error: "所选节点不存在，请重新选择" }
    });

    expect(getErrorMessage(error)).toBe("所选节点不存在，请重新选择");
  });

  it("detail 不可用时回退到 Error.message", () => {
    expect(getErrorMessage(new Error("操作失败，请稍候重试"))).toBe("操作失败，请稍候重试");
  });

  it("浏览器离线时将 fetch 传输失败本地化为网络中断提示（中英文）", async () => {
    Object.defineProperty(navigator, "onLine", { configurable: true, value: false });

    await i18n.changeLanguage("zh");
    expect(getErrorMessage(new TypeError("Failed to fetch"))).toBe("网络连接中断，请检查网络后重试。");

    await i18n.changeLanguage("en");
    expect(getErrorMessage(new TypeError("Failed to fetch"))).toBe(
      "Network connection lost. Check your connection and try again.",
    );
  });

  it("在线或无法确认离线时将常见 fetch 传输失败本地化为服务不可达提示（中英文）", async () => {
    Object.defineProperty(navigator, "onLine", { configurable: true, value: true });

    await i18n.changeLanguage("zh");
    for (const message of [
      "Failed to fetch",
      "NetworkError when attempting to fetch resource.",
      "Load failed",
      "fetch failed",
    ]) {
      expect(getErrorMessage(new TypeError(message))).toBe("暂时无法连接服务，请稍后重试。");
    }

    await i18n.changeLanguage("en");
    expect(getErrorMessage(new TypeError("Failed to fetch"))).toBe(
      "Unable to reach the service right now. Please try again later.",
    );
  });

  it("无 navigator 时将 fetch 传输失败回退为服务不可达提示", async () => {
    vi.stubGlobal("navigator", undefined);
    await i18n.changeLanguage("zh");
    expect(getErrorMessage(new TypeError("Failed to fetch"))).toBe("暂时无法连接服务，请稍后重试。");
  });

  it("保留后端 detail、带状态的错误、普通 Error、无关 TypeError 及 AbortError", () => {
    Object.defineProperty(navigator, "onLine", { configurable: true, value: false });

    const withDetail = Object.assign(new TypeError("Failed to fetch"), {
      detail: { error: "后端返回的具体错误" },
    });
    expect(getErrorMessage(withDetail)).toBe("后端返回的具体错误");

    const withStatus = Object.assign(new TypeError("Failed to fetch"), { status: 502 });
    expect(getErrorMessage(withStatus)).toBe("Failed to fetch");

    const withHttpStatus = Object.assign(new TypeError("Failed to fetch"), { httpStatus: 503 });
    expect(getErrorMessage(withHttpStatus)).toBe("Failed to fetch");

    expect(getErrorMessage(new Error("Failed to fetch"))).toBe("Failed to fetch");
    expect(getErrorMessage(new TypeError("Cannot read properties of undefined"))).toBe(
      "Cannot read properties of undefined",
    );
    const abortError = new Error("The operation was aborted.");
    abortError.name = "AbortError";
    expect(getErrorMessage(abortError)).toBe("The operation was aborted.");
    expect(getErrorMessage(new DOMException("The operation was aborted.", "AbortError"), "fallback")).toBe("fallback");
  });
});
