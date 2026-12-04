const enabled = document.querySelector("#enabled");
const extensions = document.querySelector("#extensions");
const excludedSites = document.querySelector("#excluded-sites");
const save = document.querySelector("#save");
const status = document.querySelector("#status");

chrome.storage.local.get({
  enabled: true,
  extensions: "*",
  excludedSites: "",
  lastResult: "",
}).then((settings) => {
  enabled.checked = settings.enabled;
  extensions.value = settings.extensions;
  excludedSites.value = settings.excludedSites;
  if (settings.lastResult) status.textContent = settings.lastResult;
});

enabled.addEventListener("change", async () => {
  await chrome.storage.local.set({ enabled: enabled.checked });
  status.textContent = enabled.checked
    ? "Splixo will capture supported downloads."
    : "Browser download capture is off.";
});

save.addEventListener("click", async () => {
  const allowed = extensions.value
    .split(/[,\s]+/)
    .map((extension) => extension.replace(/^\./, "").toLowerCase())
    .filter((extension) => extension === "*" || /^[a-z0-9]{1,12}$/.test(extension));
  if (allowed.length === 0) {
    status.textContent = "Enter * for all downloads, or extensions such as zip, pdf, or mp4.";
    return;
  }
  const value = [...new Set(allowed)].join(",");
  const sites = excludedSites.value
    .split(/[,\s]+/)
    .map((site) => site.trim().toLowerCase())
    .map((site) => site.replace(/^https?:\/\//, "").replace(/\/.*$/, "").replace(/^\*\./, ""))
    .filter((site) => /^[a-z0-9.-]+$/.test(site));
  await chrome.storage.local.set({ extensions: value, excludedSites: [...new Set(sites)].join(",") });
  extensions.value = value;
  excludedSites.value = [...new Set(sites)].join(",");
  status.textContent = "Download filters saved.";
});
