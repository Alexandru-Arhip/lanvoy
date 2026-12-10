import { useEffect, useState } from "react";

export type Theme = "light" | "dark";

const key = "lanvoy-theme";

/** The theme someone picked in this browser, if they picked one. */
function picked(): Theme | undefined {
  const value = localStorage.getItem(key);
  return value === "light" || value === "dark" ? value : undefined;
}

/** The theme the system asks for. */
function system(): Theme {
  return window.matchMedia("(prefers-color-scheme: dark)").matches
    ? "dark"
    : "light";
}

/**
 * The theme in use: the system's until someone picks one, which the browser
 * remembers. The stylesheet follows the data-theme attribute of the page.
 */
export function useTheme(): [Theme, () => void] {
  const [theme, setTheme] = useState<Theme>(() => picked() ?? system());

  useEffect(() => {
    if (picked()) {
      return;
    }
    const media = window.matchMedia("(prefers-color-scheme: dark)");
    const follow = () => {
      setTheme(media.matches ? "dark" : "light");
    };
    media.addEventListener("change", follow);
    return () => {
      media.removeEventListener("change", follow);
    };
  }, []);

  useEffect(() => {
    document.documentElement.dataset.theme = theme;
  }, [theme]);

  const toggle = () => {
    const next = theme === "dark" ? "light" : "dark";
    localStorage.setItem(key, next);
    setTheme(next);
  };
  return [theme, toggle];
}

/** Applies the theme before the first page draws, the sign-in page among them. */
export function applyTheme() {
  document.documentElement.dataset.theme = picked() ?? system();
}
