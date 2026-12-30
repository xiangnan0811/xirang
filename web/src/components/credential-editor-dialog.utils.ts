import type { TFunction } from "i18next";
import type { ConfigField } from "@/lib/api/credentials";

const DATABASE_NAMES: Record<string, string> = {
  mysql: "MySQL",
  postgres: "PostgreSQL",
  mongodb: "MongoDB",
  redis: "Redis",
};

/** Database name and where it runs; null for types this console has no name for. */
export function credentialTypeLabel(type: string, t: TFunction): string | null {
  if (type.startsWith("docker-")) {
    const name = DATABASE_NAMES[type.slice("docker-".length)];
    return name ? t("credentials.dockerType", { name }) : null;
  }
  return DATABASE_NAMES[type] ?? null;
}

// The server's built-in schema labels are Chinese only. Known texts are translated; any other label or
// placeholder is shown as the server sent it.
const SCHEMA_TEXT_KEYS: Record<string, string> = {
  "主机地址": "credentials.fields.host",
  "端口": "credentials.fields.port",
  "用户名": "credentials.fields.user",
  "密码": "credentials.fields.password",
  "容器名称": "credentials.fields.container",
  "默认端口": "credentials.fields.portPlaceholder",
  "数据库用户": "credentials.fields.userPlaceholder",
  "数据库密码": "credentials.fields.passwordPlaceholder",
};

function schemaText(text: string, t: TFunction): string {
  const key = SCHEMA_TEXT_KEYS[text];
  return key ? t(key) : text;
}

export function credentialFieldLabel(field: ConfigField, t: TFunction): string {
  return schemaText(field.label, t);
}

export function credentialFieldPlaceholder(field: ConfigField, t: TFunction): string {
  return schemaText(field.placeholder ?? "", t);
}

export function credentialFieldHintKey(key: string, type: string): string | null {
  if (key === "container_name") return "credentials.containerHint";
  if (key === "user" && type.endsWith("postgres")) return "credentials.postgresUserHint";
  return null;
}

/** Fields needed to reach the database; the rest is optional tuning. */
export function isPrimaryCredentialField(key: string): boolean {
  return key === "host" || key === "container_name" || key === "user" || key === "password";
}
