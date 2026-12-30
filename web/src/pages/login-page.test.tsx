import "@testing-library/jest-dom/vitest";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { RecoveryEnrollmentError } from "@/lib/api/auth-api";
import { bumpAuthSessionGeneration, dismissTOTPActivationFailure, publishTOTPActivationFailure } from "@/lib/api/core";
import { LoginPage } from "./login-page";

const { navigateMock, loginMock, apiLoginMock, apiTotpLoginMock, apiCompleteRecoveryMock, getCaptchaMock, ApiErrorClass } = vi.hoisted(() => {
  class ApiError extends Error {
    status: number;
    detail?: unknown;
    constructor(status: number, message: string, detail?: unknown) {
      super(message);
      this.name = "ApiError";
      this.status = status;
      this.detail = detail;
    }
  }
  return {
    navigateMock: vi.fn(),
    loginMock: vi.fn(),
    apiLoginMock: vi.fn(),
    apiTotpLoginMock: vi.fn(),
    apiCompleteRecoveryMock: vi.fn(),
    getCaptchaMock: vi.fn(),
    ApiErrorClass: ApiError,
  };
});

vi.mock("react-router-dom", async () => {
  const actual = await vi.importActual<typeof import("react-router-dom")>(
    "react-router-dom"
  );
  return {
    ...actual,
    useNavigate: () => navigateMock,
  };
});

vi.mock("@/lib/api/client", () => ({
  ApiError: ApiErrorClass,
  apiClient: {
    login: apiLoginMock,
    totpLogin: apiTotpLoginMock,
    completeRecoveryEnrollment: apiCompleteRecoveryMock,
    getCaptcha: getCaptchaMock,
  },
}));

vi.mock("@/context/auth-context.hooks", () => ({
  useAuth: () => ({
    isAuthenticated: false,
    login: loginMock,
  }),
}));

function renderLoginPage() {
  return renderLoginPageWithEntries(["/login"]);
}

function renderLoginPageWithEntries(initialEntries: string[]) {
  return render(
    <MemoryRouter initialEntries={initialEntries}>
      <LoginPage />
    </MemoryRouter>
  );
}

function renderLoginPageStrict() {
  return render(
    <StrictMode>
      <MemoryRouter initialEntries={["/login"]}>
        <LoginPage />
      </MemoryRouter>
    </StrictMode>,
  );
}

async function reachAuthenticatorStep(user: ReturnType<typeof userEvent.setup>) {
  await user.type(screen.getByLabelText("用户名"), "admin");
  await user.type(screen.getByLabelText("密码"), "secret");
  await user.click(screen.getByRole("button", { name: "登录控制台" }));
  await waitFor(() => {
    expect(screen.getByLabelText("验证码")).toBeInTheDocument();
  });
}

function verificationForm() {
  const form = screen.getByRole("button", { name: "验证" }).closest("form");
  if (!(form instanceof HTMLFormElement)) {
    throw new Error("missing verification form");
  }
  return form;
}

describe("LoginPage", () => {
  it("demo 模式提供 mock-only 入口且不执行登录请求", async () => {
    vi.stubEnv("VITE_ENABLE_DEMO_MODE", "true");
    const user = userEvent.setup();

    renderLoginPage();

    const demoStatus = screen.getByRole("status");
    expect(demoStatus).toHaveTextContent("演示模式仅使用模拟数据");
    expect(demoStatus).toHaveTextContent("不会连接真实服务器、SSH 密钥或备份存储。");
    expect(demoStatus).not.toHaveTextContent(/mock|Fleet Doctor/i);
    expect(demoStatus.className).toContain("text-[hsl(var(--warning-text))]");
    await user.click(screen.getByRole("button", { name: "进入演示控制台" }));

    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
    expect(apiLoginMock).not.toHaveBeenCalled();
  });

  it("renders exactly one level-1 heading without promotional cards or slogan", () => {
    renderLoginPage();

    const main = screen.getByRole("main");
    const h1s = screen.getAllByRole("heading", { level: 1 });
    expect(h1s).toHaveLength(1);
    expect(h1s[0]).toHaveTextContent("息壤集中备份管理平台");
    expect(main).toContainElement(h1s[0]);
    expect(main).toContainElement(screen.getByLabelText("用户名"));
    expect(main).toContainElement(screen.getByRole("button", { name: "登录控制台" }));
    expect(screen.queryByText(/如神话中的/)).not.toBeInTheDocument();
    expect(screen.queryByText("实时监控")).not.toBeInTheDocument();
    expect(screen.queryByText("统一编排")).not.toBeInTheDocument();
    expect(screen.queryByText("安全合规")).not.toBeInTheDocument();
  });

  beforeEach(() => {
    vi.unstubAllEnvs();
    navigateMock.mockReset();
    loginMock.mockReset();
    apiLoginMock.mockReset();
    apiTotpLoginMock.mockReset();
    apiCompleteRecoveryMock.mockReset();
    getCaptchaMock.mockReset();
    // Default: captcha channels off — no UI fields.
    getCaptchaMock.mockResolvedValue({
      enabled: false,
      secondRequired: false,
    });
  });

  it("enabled=false 时不渲染主验证码输入框", async () => {
    renderLoginPage();
    await waitFor(() => {
      expect(getCaptchaMock).toHaveBeenCalled();
    });
    expect(screen.queryByLabelText("验证码")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("二次验证码")).not.toBeInTheDocument();
  });

  it("仅二次验证码开启时只渲染二次输入框，登录 payload 只带 secondCaptcha", async () => {
    getCaptchaMock.mockResolvedValue({
      enabled: false,
      secondRequired: true,
      secondId: "sec-1",
      secondQuestion: "9 + 1 = ?",
    });
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 1, username: "admin", role: "admin" },
    });
    const user = userEvent.setup();
    renderLoginPage();
    await waitFor(() => {
      expect(screen.getByLabelText("二次验证码")).toBeInTheDocument();
    });
    expect(screen.getByText("9 + 1 = ?")).toBeInTheDocument();
    expect(screen.queryByLabelText("验证码")).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.type(screen.getByLabelText("二次验证码"), "10");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(apiLoginMock).toHaveBeenCalledWith("admin", "secret", {
        captchaId: undefined,
        captchaAnswer: undefined,
        secondCaptchaId: "sec-1",
        secondCaptchaAnswer: "10",
      });
    });
  });

  it("主验证码开启时渲染主输入框，登录时带上 captcha 字段", async () => {
    getCaptchaMock.mockResolvedValue({
      enabled: true,
      id: "cap-1",
      question: "2 + 3 = ?",
      secondRequired: false,
    });
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 1, username: "admin", role: "admin" },
    });
    const user = userEvent.setup();
    renderLoginPage();
    await waitFor(() => {
      expect(screen.getByLabelText("验证码")).toBeInTheDocument();
    });
    expect(screen.getByText("2 + 3 = ?")).toBeInTheDocument();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.type(screen.getByLabelText("验证码"), "5");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(apiLoginMock).toHaveBeenCalledWith("admin", "secret", {
        captchaId: "cap-1",
        captchaAnswer: "5",
        secondCaptchaId: undefined,
        secondCaptchaAnswer: undefined,
      });
    });
  });

  it("成功登录后调用 login 并跳转到 /app/overview", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 1, username: "admin", role: "admin" },
    });

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token", "admin", "admin", 1, false);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("密码错误时显示错误提示且不跳转", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockRejectedValue(
      new ApiErrorClass(401, "用户名或密码错误。", { error: "用户名或密码错误。" })
    );

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "wrong");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(screen.getByRole("alert")).toBeInTheDocument();
    });
    expect(screen.getByRole("alert")).toHaveTextContent("用户名或密码错误。");
    expect(navigateMock).not.toHaveBeenCalled();
    expect(loginMock).not.toHaveBeenCalled();
  });

  it("响应包含 requires_2fa 时显示两步验证步骤", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(screen.getByText("两步验证")).toBeInTheDocument();
    });
    expect(screen.getByLabelText("验证码")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "验证" })).toBeInTheDocument();
    expect(screen.queryByLabelText("用户名")).not.toBeInTheDocument();
  });

  it("两步验证成功后调用 login 并跳转", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockResolvedValue({
      token: "jwt-token-2fa",
      user: { id: 2, username: "admin", role: "admin", totpEnabled: true },
    });

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(screen.getByLabelText("验证码")).toBeInTheDocument();
    });

    await user.type(screen.getByLabelText("验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token-2fa", "admin", "admin", 2, true);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
  });

  it("成功登录后保留 redirect 查询参数中的完整返回路径", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 9, username: "admin", role: "admin" },
    });

    renderLoginPageWithEntries([
      "/login?redirect=%2Fapp%2Flogs%3Ftask%3D7%26level%3Derror%23tail",
    ]);

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token", "admin", "admin", 9, false);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/logs?task=7&level=error#tail", { replace: true });
  });

  it("忽略站外 redirect 参数，回退到站内默认页", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 10, username: "admin", role: "admin" },
    });

    renderLoginPageWithEntries(["/login?redirect=https%3A%2F%2Fevil.example%2Fphish"]);

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token", "admin", "admin", 10, false);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
  });

  it("忽略带反斜杠的畸形 redirect 参数，回退到站内默认页", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 11, username: "admin", role: "admin" },
    });

    renderLoginPageWithEntries(["/login?redirect=%2F%5Cevil.example%2Fphish"]);

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token", "admin", "admin", 11, false);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
  });

  it("账号被锁定（403）时显示无权访问错误", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockRejectedValue(new ApiErrorClass(403, "当前账号无权访问该系统。"));

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "locked");
    await user.type(screen.getByLabelText("密码"), "any");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(screen.getByRole("alert")).toBeInTheDocument();
    });
    expect(screen.getByRole("alert")).toHaveTextContent("当前账号无权访问该系统。");
    expect(loginMock).not.toHaveBeenCalled();
  });

  it("登录频率被锁定（423）时显示后端返回的锁定提示", async () => {
    const user = userEvent.setup();
    apiLoginMock.mockRejectedValue(
      new ApiErrorClass(423, "登录失败次数过多，请稍后再试", {
        error: "登录失败次数过多，请稍后再试",
      })
    );

    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "locked");
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(screen.getByRole("alert")).toBeInTheDocument();
    });
    expect(screen.getByRole("alert")).toHaveTextContent("登录失败次数过多，请稍后再试");
    expect(loginMock).not.toHaveBeenCalled();
  });

  it("切换验证模式时清空已输入秘密和错误并聚焦同一输入框", async () => {
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockRejectedValue(
      new ApiErrorClass(401, "验证码错误", { error: "验证码错误" }),
    );
    const user = userEvent.setup();
    renderLoginPage();
    await reachAuthenticatorStep(user);

    const totpInput = screen.getByLabelText("验证码");
    expect(totpInput).toHaveAttribute("type", "text");
    expect(totpInput).toHaveAttribute("inputmode", "numeric");
    expect(totpInput).toHaveAttribute("autocomplete", "one-time-code");
    expect(totpInput).not.toHaveAttribute("maxlength");
    expect(totpInput).not.toHaveAttribute("pattern");
    expect(totpInput).toHaveAttribute("aria-describedby", "login-verification-help");
    expect(document.getElementById("login-verification-help")).toHaveTextContent(
      "请输入验证器 App 中的验证码。",
    );
    expect(screen.getAllByText("请输入验证器 App 中的验证码。")).toHaveLength(1);

    await user.type(totpInput, "123456");
    await user.click(screen.getByRole("button", { name: "验证" }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("返回登录重新开始");
    });

    await user.click(screen.getByRole("button", { name: "使用恢复码" }));

    const recoveryInput = screen.getByLabelText("恢复码");
    expect(recoveryInput).toBe(totpInput);
    expect(recoveryInput).toHaveValue("");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(recoveryInput).toHaveAttribute("aria-invalid", "false");
    expect(recoveryInput).toHaveAttribute("inputmode", "text");
    expect(recoveryInput).toHaveAttribute("autocomplete", "off");
    expect(recoveryInput).toHaveAttribute("autocapitalize", "none");
    expect(recoveryInput).toHaveAttribute("spellcheck", "false");
    expect(recoveryInput).not.toHaveAttribute("maxlength");
    expect(document.getElementById("login-verification-help")).toHaveTextContent(
      "恢复码为 8 位字母数字，每个只能使用一次，大小写均可。",
    );
    expect(screen.getAllByText("恢复码为 8 位字母数字，每个只能使用一次，大小写均可。")).toHaveLength(1);
    expect(screen.queryByText("请输入验证器 App 中的验证码。")).not.toBeInTheDocument();
    await waitFor(() => {
      expect(recoveryInput).toHaveFocus();
    });

    await user.type(recoveryInput, "AbCd2345");
    await user.click(screen.getByRole("button", { name: "使用验证器验证码" }));
    const totpAgain = screen.getByLabelText("验证码");
    expect(totpAgain).toBe(recoveryInput);
    expect(totpAgain).toHaveValue("");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await waitFor(() => {
      expect(totpAgain).toHaveFocus();
    });
  });

  it("粘贴含首尾空白的恢复码时保留空白和大小写并不截断", async () => {
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockResolvedValue({
      token: "jwt-recovery",
      user: { id: 3, username: "admin", role: "admin", totpEnabled: true },
    });
    const user = userEvent.setup();
    renderLoginPage();
    await reachAuthenticatorStep(user);
    await user.click(screen.getByRole("button", { name: "使用恢复码" }));

    const recoveryInput = screen.getByLabelText("恢复码");
    await user.click(recoveryInput);
    // 单行输入会去掉换行；空格、制表符和大小写必须原样留下。
    await user.paste(" \tAbCd2345 \r\n");

    expect(recoveryInput).toHaveValue(" \tAbCd2345 ");
    expect(recoveryInput).not.toHaveAttribute("maxlength");
    await user.click(screen.getByRole("button", { name: "验证" }));

    await waitFor(() => {
      expect(apiTotpLoginMock).toHaveBeenCalledWith("temp-login-token", " \tAbCd2345 ");
    });
    expect(loginMock).toHaveBeenCalledWith("jwt-recovery", "admin", "admin", 3, true);
  });

  it("返回登录后新的待验证步骤不恢复旧模式、输入和错误", async () => {
    apiLoginMock
      .mockResolvedValueOnce({ requires2FA: true, loginToken: "pending-1" })
      .mockResolvedValueOnce({ requires2FA: true, loginToken: "pending-2" });
    apiTotpLoginMock
      .mockRejectedValueOnce(new ApiErrorClass(401, "登录步骤已过期", { error: "登录步骤已过期" }))
      .mockResolvedValueOnce({
        token: "jwt-after-back",
        user: { id: 4, username: "admin", role: "admin", totpEnabled: true },
      });
    const user = userEvent.setup();
    renderLoginPage();
    await waitFor(() => {
      expect(getCaptchaMock).toHaveBeenCalledTimes(1);
    });
    await reachAuthenticatorStep(user);

    await user.click(screen.getByRole("button", { name: "使用恢复码" }));
    await user.type(screen.getByLabelText("恢复码"), "AbCd2345");
    await user.click(screen.getByRole("button", { name: "验证" }));
    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent("返回登录重新开始");
    });
    expect(screen.queryByText("登录步骤已过期")).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "返回登录" }));

    expect(screen.getByLabelText("用户名")).toHaveValue("admin");
    expect(screen.getByLabelText("密码")).toHaveValue("secret");
    expect(screen.queryByLabelText("恢复码")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await waitFor(() => {
      expect(getCaptchaMock).toHaveBeenCalledTimes(2);
    });

    await user.click(screen.getByRole("button", { name: "登录控制台" }));
    await waitFor(() => {
      expect(screen.getByLabelText("验证码")).toHaveValue("");
    });
    expect(screen.getByRole("button", { name: "使用恢复码" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "使用验证器验证码" })).not.toBeInTheDocument();
    expect(document.getElementById("login-verification-help")).toHaveTextContent(
      "请输入验证器 App 中的验证码。",
    );
    expect(screen.queryByText("恢复码为 8 位字母数字，每个只能使用一次，大小写均可。")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("验证码"), "654321");
    await user.click(screen.getByRole("button", { name: "验证" }));
    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-after-back", "admin", "admin", 4, true);
    });
    expect(apiTotpLoginMock).toHaveBeenNthCalledWith(1, "pending-1", "AbCd2345");
    expect(apiTotpLoginMock).toHaveBeenNthCalledWith(2, "pending-2", "654321");
  });

  it("验证请求未返回时不能切换模式、返回或重复提交", async () => {
    let resolveTotp: (value: {
      token: string;
      user: { id: number; username: string; role: string; totpEnabled: boolean };
    }) => void = () => {};
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveTotp = resolve;
        }),
    );
    const user = userEvent.setup();
    renderLoginPage();
    await reachAuthenticatorStep(user);
    await user.type(screen.getByLabelText("验证码"), "123456");

    const form = verificationForm();
    fireEvent.submit(form);
    fireEvent.submit(form);

    expect(apiTotpLoginMock).toHaveBeenCalledTimes(1);
    expect(apiTotpLoginMock).toHaveBeenCalledWith("temp-login-token", "123456");
    expect(screen.getByLabelText("验证码")).toBeDisabled();
    expect(screen.getByLabelText("验证码")).toHaveValue("123456");
    expect(screen.getByRole("button", { name: "使用恢复码" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "返回登录" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "验证" })).toBeDisabled();
    expect(screen.queryByLabelText("用户名")).not.toBeInTheDocument();

    fireEvent.submit(form);
    expect(apiTotpLoginMock).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveTotp({
        token: "jwt-token-2fa",
        user: { id: 2, username: "admin", role: "admin", totpEnabled: true },
      });
    });
    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledTimes(1);
    });
    expect(loginMock).toHaveBeenCalledWith("jwt-token-2fa", "admin", "admin", 2, true);
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
    expect(screen.getByLabelText("验证码")).toHaveValue("");
  });

  it("页面卸载后迟到的验证成功不安装身份", async () => {
    let resolveTotp: (value: {
      token: string;
      user: { id: number; username: string; role: string; totpEnabled: boolean };
    }) => void = () => {};
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveTotp = resolve;
        }),
    );
    const user = userEvent.setup();
    const { unmount } = renderLoginPageStrict();
    await reachAuthenticatorStep(user);
    await user.type(screen.getByLabelText("验证码"), "123456");
    fireEvent.submit(verificationForm());
    await waitFor(() => {
      expect(apiTotpLoginMock).toHaveBeenCalledTimes(1);
    });

    unmount();
    await act(async () => {
      resolveTotp({
        token: "jwt-late",
        user: { id: 2, username: "admin", role: "admin", totpEnabled: true },
      });
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();
  });

  it("验证返回 401 时显示重新开始提示且不自动重试", async () => {
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockRejectedValue(
      new ApiErrorClass(401, "登录步骤已过期", { error: "登录步骤已过期" }),
    );
    const user = userEvent.setup();
    renderLoginPage();
    await reachAuthenticatorStep(user);
    await user.type(screen.getByLabelText("验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证" }));

    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(
        "验证码不正确，或本次登录步骤已失效。请检查后重试，或返回登录重新开始。",
      );
    });
    expect(screen.queryByText("登录步骤已过期")).not.toBeInTheDocument();
    expect(screen.getByLabelText("验证码")).toHaveValue("123456");
    expect(screen.getByLabelText("验证码")).toBeEnabled();
    expect(screen.getByLabelText("验证码")).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByLabelText("验证码")).toHaveAttribute("aria-errormessage", "login-form-error");
    expect(screen.getByRole("button", { name: "验证" })).toBeEnabled();
    expect(screen.getByRole("button", { name: "返回登录" })).toBeEnabled();
    expect(screen.queryByLabelText("用户名")).not.toBeInTheDocument();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(apiTotpLoginMock).toHaveBeenCalledTimes(1);
  });

  it("StrictMode 重新挂载后两步验证成功仍会安装身份", async () => {
    apiLoginMock.mockResolvedValue({
      requires2FA: true,
      loginToken: "temp-login-token",
    });
    apiTotpLoginMock.mockResolvedValue({
      token: "jwt-token-2fa",
      user: { id: 2, username: "admin", role: "admin", totpEnabled: true },
    });
    const user = userEvent.setup();
    renderLoginPageStrict();
    await reachAuthenticatorStep(user);
    await user.type(screen.getByLabelText("验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证" }));

    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-token-2fa", "admin", "admin", 2, true);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/overview", { replace: true });
    expect(screen.getByLabelText("验证码")).toHaveValue("");
  });
});

describe("LoginPage required fields", () => {
  beforeEach(() => {
    vi.unstubAllEnvs();
    navigateMock.mockReset();
    loginMock.mockReset();
    apiLoginMock.mockReset();
    apiTotpLoginMock.mockReset();
    getCaptchaMock.mockReset();
    getCaptchaMock.mockResolvedValue({ enabled: false, secondRequired: false });
  });

  it("空提交逐项提示、聚焦首个错误项且不发请求，输入后只清除该项", async () => {
    getCaptchaMock.mockResolvedValue({
      enabled: true,
      id: "cap-1",
      question: "2 + 3 = ?",
      secondRequired: true,
      secondId: "sec-1",
      secondQuestion: "9 + 1 = ?",
    });
    const user = userEvent.setup();
    renderLoginPage();
    await screen.findByLabelText("二次验证码");

    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    const username = screen.getByLabelText("用户名");
    const password = screen.getByLabelText("密码");
    expect(username).toHaveFocus();
    expect(username).toHaveAccessibleDescription("请输入用户名");
    expect(password).toHaveAccessibleDescription("请输入密码");
    expect(screen.getByLabelText("验证码")).toHaveAccessibleDescription("请输入验证码的计算结果 2 + 3 = ?");
    expect(screen.getByLabelText("二次验证码")).toHaveAccessibleDescription("请输入二次验证码的计算结果 9 + 1 = ?");
    expect(screen.getAllByRole("alert")).toHaveLength(4);
    expect(apiLoginMock).not.toHaveBeenCalled();

    await user.type(username, "admin");
    expect(username).toHaveAttribute("aria-invalid", "false");
    expect(username).not.toHaveAccessibleDescription();
    expect(password).toHaveAttribute("aria-invalid", "true");

    await user.keyboard("{Enter}");
    expect(password).toHaveFocus();
    expect(apiLoginMock).not.toHaveBeenCalled();
  });

  it("用户名只含空白时拒绝，密码中的空白原样提交", async () => {
    apiLoginMock.mockResolvedValue({
      token: "jwt-token",
      user: { id: 1, username: "admin", role: "admin" },
    });
    const user = userEvent.setup();
    renderLoginPage();

    await user.type(screen.getByLabelText("用户名"), "   ");
    await user.type(screen.getByLabelText("密码"), "  ");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    expect(screen.getByRole("alert")).toHaveTextContent("请输入用户名");
    expect(screen.getByLabelText("用户名")).toHaveFocus();
    expect(apiLoginMock).not.toHaveBeenCalled();

    await user.clear(screen.getByLabelText("用户名"));
    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    await waitFor(() => {
      expect(apiLoginMock).toHaveBeenCalledWith("admin", "  ", expect.anything());
    });
  });

  it("凭据被拒后清空密码再提交，字段提示取代旧的表单错误", async () => {
    apiLoginMock.mockRejectedValue(new ApiErrorClass(401, "用户名或密码错误。"));
    const user = userEvent.setup();
    renderLoginPage();
    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "wrong");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("用户名或密码错误。");

    await user.clear(screen.getByLabelText("密码"));
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    expect(screen.getByRole("alert")).toHaveTextContent("请输入密码");
    expect(screen.getByLabelText("用户名")).toHaveAttribute("aria-invalid", "false");
    expect(apiLoginMock).toHaveBeenCalledTimes(1);
  });

  it("两步验证空提交按当前模式提示，切换模式时清除且不消耗登录步骤", async () => {
    apiLoginMock.mockResolvedValue({ requires2FA: true, loginToken: "temp-login-token" });
    apiTotpLoginMock.mockResolvedValue({
      token: "jwt-token-2fa",
      user: { id: 2, username: "admin", role: "admin", totpEnabled: true },
    });
    const user = userEvent.setup();
    renderLoginPage();
    await reachAuthenticatorStep(user);

    await user.click(screen.getByRole("button", { name: "验证" }));
    expect(screen.getByRole("alert")).toHaveTextContent("请输入验证器 App 中的验证码");
    expect(screen.getByLabelText("验证码")).toHaveFocus();

    await user.click(screen.getByRole("button", { name: "使用恢复码" }));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await user.type(screen.getByLabelText("恢复码"), "  ");
    await user.click(screen.getByRole("button", { name: "验证" }));
    expect(screen.getByRole("alert")).toHaveTextContent("请输入恢复码");
    expect(apiTotpLoginMock).not.toHaveBeenCalled();

    await user.clear(screen.getByLabelText("恢复码"));
    await user.type(screen.getByLabelText("恢复码"), "AbCd2345");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "验证" }));
    await waitFor(() => {
      expect(apiTotpLoginMock).toHaveBeenCalledWith("temp-login-token", "AbCd2345");
    });
  });
});

const RECOVERY_SECRET = "JBSWY3DPEHPK3PXP";
const RECOVERY_TOKEN = "recovery.token.value";
const NEW_RECOVERY_CODES = ["AAAA1111", "BBBB2222", "CCCC3333", "DDDD4444", "EEEE5555", "FFFF6666", "GGGG7777", "HHHH8888"];

function recoveryChallenge(expiresInMs = 10 * 60_000) {
  const expiresAtMs = Date.now() + expiresInMs;
  return {
    recoveryEnrollment: {
      recoveryToken: RECOVERY_TOKEN,
      secret: RECOVERY_SECRET,
      qrUrl: `otpauth://totp/XiRang:admin?issuer=XiRang&secret=${RECOVERY_SECRET}`,
      issuer: "XiRang",
      enrollmentId: "enrollment-1",
      expiresAt: new Date(expiresAtMs).toISOString(),
      expiresAtMs,
    },
  };
}

function deferred<T>() {
  let resolve: (value: T) => void = () => {};
  let reject: (reason: unknown) => void = () => {};
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function storageDump(): string {
  const entries: string[] = [];
  for (const storage of [sessionStorage, localStorage]) {
    for (let index = 0; index < storage.length; index += 1) {
      const key = storage.key(index) ?? "";
      entries.push(`${key}=${storage.getItem(key) ?? ""}`);
    }
  }
  return entries.join("\n");
}

function passwordForm() {
  const form = screen.getByRole("button", { name: "登录控制台" }).closest("form");
  if (!(form instanceof HTMLFormElement)) throw new Error("missing password form");
  return form;
}

function recoveryForm() {
  const form = screen.getByTestId("recovery-enrollment-panel");
  if (!(form instanceof HTMLFormElement)) throw new Error("missing recovery form");
  return form;
}

async function typeCredentials(user: UserEvent) {
  await user.type(screen.getByLabelText("用户名"), "admin");
  await user.type(screen.getByLabelText("密码"), "secret");
}

async function reachRecoveryEnrollment(user: UserEvent, expiresInMs?: number) {
  apiLoginMock.mockImplementationOnce(() => Promise.resolve(recoveryChallenge(expiresInMs)));
  await typeCredentials(user);
  await user.click(screen.getByRole("button", { name: "登录控制台" }));
  await screen.findByTestId("recovery-enrollment-panel");
}

function notice() {
  return screen.getByTestId("recovery-enrollment-notice");
}

describe("LoginPage offline-recovery enrollment", () => {
  const fetchMock = vi.fn();

  beforeEach(() => {
    vi.unstubAllEnvs();
    sessionStorage.clear();
    navigateMock.mockReset();
    loginMock.mockReset();
    apiLoginMock.mockReset();
    apiTotpLoginMock.mockReset();
    apiCompleteRecoveryMock.mockReset();
    getCaptchaMock.mockReset();
    getCaptchaMock.mockResolvedValue({ enabled: false, secondRequired: false });
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("shows only a page-local QR and secret without installing any identity or touching storage", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);

    expect(screen.getByRole("heading", { level: 2, name: "绑定新的验证器" })).toBeInTheDocument();
    expect(await screen.findByRole("img", { name: "绑定新验证器的二维码" })).toBeInTheDocument();
    expect(screen.getByTestId("recovery-enrollment-secret")).toHaveTextContent(RECOVERY_SECRET);
    expect(screen.getByLabelText("新验证器上的验证码")).toHaveValue("");
    expect(screen.queryByLabelText("密码")).not.toBeInTheDocument();
    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();
    expect(apiTotpLoginMock).not.toHaveBeenCalled();
    expect(apiCompleteRecoveryMock).not.toHaveBeenCalled();
    expect(fetchMock).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(RECOVERY_TOKEN);
    expect(storageDump()).not.toContain(RECOVERY_SECRET);
    expect(sessionStorage.length).toBe(0);
    await waitFor(() => {
      expect(screen.getByLabelText("新验证器上的验证码")).toHaveFocus();
    });
  });

  it("completes binding, shows only this response's codes, gates return on saving, then requires a normal login", async () => {
    const user = userEvent.setup();
    renderLoginPageWithEntries(["/login?redirect=%2Fapp%2Fnodes"]);
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(1));
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockResolvedValueOnce({ recoveryCodes: NEW_RECOVERY_CODES });

    await user.type(screen.getByLabelText("新验证器上的验证码"), "123 456");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));

    await screen.findByTestId("recovery-codes-panel");
    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);
    expect(apiCompleteRecoveryMock).toHaveBeenCalledWith(RECOVERY_TOKEN, "123456");
    const items = screen.getAllByTestId("recovery-enrollment-code-item");
    expect(items.map((item) => item.textContent)).toEqual(NEW_RECOVERY_CODES);
    expect(screen.queryByTestId("recovery-enrollment-secret")).not.toBeInTheDocument();
    expect(screen.queryByRole("img", { name: "绑定新验证器的二维码" })).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(NEW_RECOVERY_CODES[0]);

    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValueOnce(new Error("denied"));
    await user.click(screen.getByTestId("recovery-enrollment-copy"));
    expect(await screen.findByRole("alert")).toHaveTextContent("复制失败");
    expect(screen.getAllByTestId("recovery-enrollment-code-item")).toHaveLength(8);

    const returnButton = screen.getByTestId("recovery-enrollment-return");
    expect(returnButton).toBeDisabled();
    await user.click(returnButton);
    expect(screen.getByTestId("recovery-codes-panel")).toBeInTheDocument();

    await user.click(screen.getByLabelText("我已将这些恢复码妥善保存"));
    expect(returnButton).toBeEnabled();
    await user.click(returnButton);

    expect(screen.queryByTestId("recovery-codes-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(NEW_RECOVERY_CODES[0]);
    expect(notice()).toHaveTextContent("绑定已完成");
    expect(screen.getByLabelText("用户名")).toHaveValue("admin");
    expect(screen.getByLabelText("密码")).toHaveValue("");
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(2));
    expect(apiLoginMock).toHaveBeenCalledTimes(1);
    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();

    apiLoginMock.mockResolvedValueOnce({ token: "jwt-new", user: { id: 7, username: "admin", role: "admin", totpEnabled: true } });
    await user.type(screen.getByLabelText("密码"), "secret");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));
    await waitFor(() => {
      expect(loginMock).toHaveBeenCalledWith("jwt-new", "admin", "admin", 7, true);
    });
    expect(navigateMock).toHaveBeenCalledWith("/app/nodes", { replace: true });
  });

  it("lets a wrong code be retried explicitly without leaving the enrollment", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock
      .mockRejectedValueOnce(new RecoveryEnrollmentError("code-invalid"))
      .mockResolvedValueOnce({ recoveryCodes: NEW_RECOVERY_CODES });

    await user.type(screen.getByLabelText("新验证器上的验证码"), "111111");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("验证码不正确");
    expect(screen.getByTestId("recovery-enrollment-secret")).toHaveTextContent(RECOVERY_SECRET);
    expect(screen.getByLabelText("新验证器上的验证码")).toHaveValue("");
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 0));
    });
    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);

    await user.type(screen.getByLabelText("新验证器上的验证码"), "222222");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));
    await screen.findByTestId("recovery-codes-panel");
    expect(apiCompleteRecoveryMock).toHaveBeenNthCalledWith(2, RECOVERY_TOKEN, "222222");
  });

  it("rejects a malformed code locally without sending", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);

    await user.type(screen.getByLabelText("新验证器上的验证码"), "12a");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));

    expect(screen.getByRole("alert")).toHaveTextContent("6 位验证码");
    expect(apiCompleteRecoveryMock).not.toHaveBeenCalled();
  });

  it("treats an unknown verification outcome as unknown, clears the secret and never replays", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockRejectedValueOnce(new RecoveryEnrollmentError("unknown"));

    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));

    expect(await screen.findByTestId("recovery-enrollment-notice")).toHaveTextContent("绑定结果未知");
    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(screen.getByLabelText("密码")).toHaveValue("");
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);
    expect(loginMock).not.toHaveBeenCalled();
  });

  it("returns to password login when the enrollment is no longer valid", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockRejectedValueOnce(new RecoveryEnrollmentError("enrollment-invalid"));

    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));

    expect(await screen.findByTestId("recovery-enrollment-notice")).toHaveTextContent("本次绑定已失效");
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
  });

  it("blocks duplicate verification and back while a verification is pending", async () => {
    const pending = deferred<{ recoveryCodes: string[] }>();
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockReturnValueOnce(pending.promise);
    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");

    fireEvent.submit(recoveryForm());
    fireEvent.submit(recoveryForm());

    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId("recovery-enrollment-back")).toBeDisabled();
    expect(screen.getByTestId("recovery-enrollment-verify")).toBeDisabled();
    expect(screen.getByRole("status")).toHaveTextContent("正在验证");
    fireEvent.click(screen.getByTestId("recovery-enrollment-back"));
    expect(screen.getByTestId("recovery-enrollment-panel")).toBeInTheDocument();

    await act(async () => {
      pending.resolve({ recoveryCodes: NEW_RECOVERY_CODES });
    });
    await screen.findByTestId("recovery-codes-panel");
    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);
  });

  it("back clears the enrollment and refreshes captcha without a notice", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(1));
    await reachRecoveryEnrollment(user);

    await user.click(screen.getByTestId("recovery-enrollment-back"));

    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(screen.queryByTestId("recovery-enrollment-notice")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(screen.getByLabelText("密码")).toHaveValue("");
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(2));
  });

  it("expires on the conservative local deadline and clears the secret without any request", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user, 400);

    await waitFor(() => {
      expect(notice()).toHaveTextContent("已过期");
    }, { timeout: 3000 });
    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(apiCompleteRecoveryMock).not.toHaveBeenCalled();
  });

  it("does not show an already-expired enrollment", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    apiLoginMock.mockResolvedValueOnce(recoveryChallenge(-1000));
    await typeCredentials(user);
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    expect(await screen.findByTestId("recovery-enrollment-notice")).toHaveTextContent("已过期");
    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
  });

  it("expiry during a pending verification clears the secret and reports an unknown result, not a rollback", async () => {
    const pending = deferred<{ recoveryCodes: string[] }>();
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user, 1500);
    apiCompleteRecoveryMock.mockReturnValueOnce(pending.promise);
    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");
    fireEvent.submit(recoveryForm());

    await waitFor(() => {
      expect(notice()).toHaveTextContent("绑定结果未知");
    }, { timeout: 4000 });
    expect(notice()).not.toHaveTextContent("已过期");
    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(screen.getByRole("button", { name: "登录控制台" })).toBeEnabled();

    await act(async () => {
      pending.resolve({ recoveryCodes: NEW_RECOVERY_CODES });
    });
    expect(screen.queryByTestId("recovery-codes-panel")).not.toBeInTheDocument();
    expect(apiCompleteRecoveryMock).toHaveBeenCalledTimes(1);
  }, 10_000);

  it("clears the enrollment immediately on an identity change, even A→B→A", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);

    act(() => {
      bumpAuthSessionGeneration();
      bumpAuthSessionGeneration();
    });

    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(notice()).toHaveTextContent("绑定二维码已清除");
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(2));
  });

  it("drops a verification result that arrives after an identity change and reports it as unknown", async () => {
    const pending = deferred<{ recoveryCodes: string[] }>();
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockReturnValueOnce(pending.promise);
    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");
    fireEvent.submit(recoveryForm());

    act(() => {
      bumpAuthSessionGeneration();
    });
    expect(notice()).toHaveTextContent("绑定结果未知");

    await act(async () => {
      pending.resolve({ recoveryCodes: NEW_RECOVERY_CODES });
    });
    expect(screen.queryByTestId("recovery-codes-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(NEW_RECOVERY_CODES[0]);
  });

  it("clears displayed recovery codes on an identity change", async () => {
    const user = userEvent.setup();
    renderLoginPage();
    await reachRecoveryEnrollment(user);
    apiCompleteRecoveryMock.mockResolvedValueOnce({ recoveryCodes: NEW_RECOVERY_CODES });
    await user.type(screen.getByLabelText("新验证器上的验证码"), "123456");
    await user.click(screen.getByRole("button", { name: "验证并完成绑定" }));
    await screen.findByTestId("recovery-codes-panel");

    act(() => {
      bumpAuthSessionGeneration();
    });

    expect(screen.queryByTestId("recovery-codes-panel")).not.toBeInTheDocument();
    expect(notice()).toHaveTextContent("恢复码已从屏幕清除");
    expect(document.body.textContent).not.toContain(NEW_RECOVERY_CODES[0]);
    await waitFor(() => expect(getCaptchaMock).toHaveBeenCalledTimes(2));
  });

  it("password submit is single-flight and ignores a response that lands after an identity change", async () => {
    const pending = deferred<unknown>();
    apiLoginMock.mockReturnValueOnce(pending.promise);
    const user = userEvent.setup();
    renderLoginPage();
    await typeCredentials(user);

    fireEvent.submit(passwordForm());
    fireEvent.submit(passwordForm());
    expect(apiLoginMock).toHaveBeenCalledTimes(1);

    act(() => {
      bumpAuthSessionGeneration();
    });
    await act(async () => {
      pending.resolve(recoveryChallenge());
    });

    expect(screen.queryByTestId("recovery-enrollment-panel")).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain(RECOVERY_SECRET);
    expect(screen.getByRole("button", { name: "登录控制台" })).toBeEnabled();
  });

  it("does not install a stale ordinary session that lands after an identity change", async () => {
    const pending = deferred<unknown>();
    apiLoginMock.mockReturnValueOnce(pending.promise);
    const user = userEvent.setup();
    renderLoginPage();
    await typeCredentials(user);
    fireEvent.submit(passwordForm());

    act(() => {
      bumpAuthSessionGeneration();
    });
    await act(async () => {
      pending.resolve({ token: "jwt-stale", user: { id: 1, username: "admin", role: "admin" } });
    });

    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();
  });

  it("ignores a recovery response that lands after unmount", async () => {
    const pending = deferred<unknown>();
    apiLoginMock.mockReturnValueOnce(pending.promise);
    const user = userEvent.setup();
    const { unmount } = renderLoginPageStrict();
    await typeCredentials(user);
    fireEvent.submit(passwordForm());
    unmount();

    await act(async () => {
      pending.resolve(recoveryChallenge());
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(loginMock).not.toHaveBeenCalled();
    expect(navigateMock).not.toHaveBeenCalled();
    expect(storageDump()).not.toContain(RECOVERY_SECRET);
  });
});

describe("LoginPage session expired notice", () => {
  beforeEach(() => {
    vi.unstubAllEnvs();
    sessionStorage.clear();
    dismissTOTPActivationFailure();
    navigateMock.mockReset();
    loginMock.mockReset();
    apiLoginMock.mockReset();
    apiTotpLoginMock.mockReset();
    apiCompleteRecoveryMock.mockReset();
    getCaptchaMock.mockReset();
    getCaptchaMock.mockResolvedValue({ enabled: false, secondRequired: false });
  });

  afterEach(() => {
    dismissTOTPActivationFailure();
    sessionStorage.clear();
  });

  it("shows the localized accessible notice once (even under StrictMode) and clears it on next mount", () => {
    sessionStorage.setItem("xirang-session-expired-notice", "1");

    const first = renderLoginPageStrict();
    const alert = screen.getByTestId("session-expired-notice");
    expect(alert).toHaveTextContent("登录已过期，请重新登录。");
    expect(screen.getByRole("alert")).toHaveTextContent("登录已过期，请重新登录。");
    expect(sessionStorage.getItem("xirang-session-expired-notice")).toBeNull();
    first.unmount();

    renderLoginPage();
    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
  });

  it("clears the notice on the next submit before showing validation or credential errors", async () => {
    sessionStorage.setItem("xirang-session-expired-notice", "1");
    apiLoginMock.mockRejectedValueOnce(new ApiErrorClass(401, "用户名或密码错误。"));
    const user = userEvent.setup();

    renderLoginPage();
    expect(screen.getByTestId("session-expired-notice")).toHaveTextContent("登录已过期，请重新登录。");

    await user.type(screen.getByLabelText("用户名"), "admin");
    await user.type(screen.getByLabelText("密码"), "wrong");
    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("用户名或密码错误。");
    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
  });

  it("clears the notice on an empty submit as well", async () => {
    sessionStorage.setItem("xirang-session-expired-notice", "1");
    const user = userEvent.setup();

    renderLoginPage();
    expect(screen.getByTestId("session-expired-notice")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "登录控制台" }));

    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
    expect(screen.getByText("请输入用户名")).toBeInTheDocument();
  });

  it("does not show the notice on normal unauthenticated visits or redirects without the marker", () => {
    renderLoginPageWithEntries(["/login?redirect=%2Fapp%2Ftasks"]);

    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("suppresses and clears the marker when a TOTP activation failure notice is active", () => {
    sessionStorage.setItem("xirang-session-expired-notice", "1");
    publishTOTPActivationFailure("uncertain");
    // publishTOTPActivationFailure clears the marker; restore it to simulate the race after /auth/2fa/verify 401.
    sessionStorage.setItem("xirang-session-expired-notice", "1");

    renderLoginPage();

    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
    expect(sessionStorage.getItem("xirang-session-expired-notice")).toBeNull();
  });

  it("replaces the session expired notice instead of stacking it with a recovery notice", async () => {
    sessionStorage.setItem("xirang-session-expired-notice", "1");
    const user = userEvent.setup();

    renderLoginPage();
    expect(screen.getByTestId("session-expired-notice")).toBeInTheDocument();

    await reachRecoveryEnrollment(user);
    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();

    act(() => {
      bumpAuthSessionGeneration();
    });
    expect(screen.getByTestId("recovery-enrollment-notice")).toHaveTextContent("绑定二维码已清除");
    expect(screen.queryByTestId("session-expired-notice")).not.toBeInTheDocument();
  });
});
