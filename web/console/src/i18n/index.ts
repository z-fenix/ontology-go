import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import { enUS } from "./en-US";
import { zhCN } from "./zh-CN";

export type AppLocale = "zh-CN" | "en-US";

export const LOCALE_STORAGE_KEY = "ontology_console_lang";

export function normalizeLocale(raw?: string | null): AppLocale {
  if (!raw) return "zh-CN";
  return raw.toLowerCase().startsWith("en") ? "en-US" : "zh-CN";
}

function detectInitialLocale(): AppLocale {
  if (typeof window !== "undefined") {
    const qs = new URLSearchParams(window.location.search).get("lang");
    if (qs) {
      const loc = normalizeLocale(qs);
      localStorage.setItem(LOCALE_STORAGE_KEY, loc);
      return loc;
    }
    const saved = localStorage.getItem(LOCALE_STORAGE_KEY);
    if (saved) return normalizeLocale(saved);
  }
  return "zh-CN";
}

const initialLocale = detectInitialLocale();

if (typeof document !== "undefined") {
  document.documentElement.lang = initialLocale;
}

void i18n.use(initReactI18next).init({
  lng: initialLocale,
  fallbackLng: "zh-CN",
  interpolation: { escapeValue: false },
  resources: {
    "zh-CN": { translation: zhCN },
    "en-US": { translation: enUS },
  },
});

export function getCurrentLocale(): AppLocale {
  return normalizeLocale(i18n.language);
}

export function setAppLocale(locale: AppLocale): void {
  const norm = normalizeLocale(locale);
  if (typeof window !== "undefined") {
    localStorage.setItem(LOCALE_STORAGE_KEY, norm);
  }
  if (typeof document !== "undefined") {
    document.documentElement.lang = norm;
    document.title = norm === "en-US" ? enUS.common.pageTitle : zhCN.common.pageTitle;
  }
  void i18n.changeLanguage(norm);
}

export default i18n;
