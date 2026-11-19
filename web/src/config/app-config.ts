import packageJson from "../../package.json";

const currentYear = new Date().getFullYear();

export const APP_CONFIG = {
  name: "CTFTutor",
  version: packageJson.version,
  copyright: `© ${currentYear}, CTFTutor.`,
  meta: {
    title: "CTFTutor — CTF 解题与教学平台",
    description: "AI 驱动的 CTF 解题与教学闭环系统",
  },
};
