// WebApps' license page (license.html): what the license covers, in the person's language. Its text stays as it is.

import { lang, w } from "./words.js";

document.documentElement.lang = lang;
document.title = "WebApps · " + w("licenseTitle");
const put = (id: string, text: string): void => {
  const el = document.getElementById(id);
  if (el) el.textContent = text;
};
put("license-back", w("licenseBack"));
put("license-title", w("licenseTitle"));
put("license-what", w("licenseWhat"));
put("license-as-is", w("licenseAsIs"));
put("license-parts", w("licenseParts"));
put("license-notices", w("licenseNotices"));
put("license-text-title", w("licenseText"));
