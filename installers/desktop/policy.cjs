"use strict";

const { isAbsolute } = require("node:path");
const { isIP } = require("node:net");

// The helper is the only source of a window's initial address. Never recover a
// ticket from an OS link, browser profile, command line or previous navigation.
function launchURL(text, origin) {
  const prefix = origin + "/#launch=";
  if (typeof text !== "string" || !text.startsWith(prefix) || !text.endsWith("\n")) return null;
  const fragment = text.slice(prefix.length, -1);
  return /^[a-f0-9]{64}(?:&(?:app|add|offer)=[a-zA-Z0-9%._~+-]+)?$/.test(fragment) ? text.slice(0, -1) : null;
}

// Windows can put a protocol activation on the command line. Pass exactly
// one value after --, never a switch, a network share or an arbitrary file.
function offer(value) {
  if (typeof value !== "string" || !value || value.length > 32768 || /[\x00-\x1f\x7f]/.test(value)) return null;
  if (/^webapps:.+/i.test(value)) return value;
  if (/^[\\/]{2}/.test(value) || !isAbsolute(value) || !/\.webapp$/i.test(value)) return null;
  if (process.platform === "win32" && !/^[a-z]:[\\/][^:]+$/i.test(value)) return null;
  return value;
}

// Native consent displays only the canonical host. Query strings may contain
// OAuth state. No file paths, protocols handled by other apps or local names.
function externalURL(text) {
  if (typeof text !== "string" || !/^https:\/\//i.test(text) || /[\s\\\x00-\x1f\x7f]/.test(text)) return null;
  const u = URL.parse(text);
  if (!u || u.username || u.password || u.port || isIP(u.hostname) ||
      !/^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$/.test(u.hostname) ||
      /\.(localhost|local)$/.test(u.hostname)) return null;
  return u.href;
}

// Older installations keep their original id.localhost. Go validates the
// precise host, token and grants against the installed app in both cases.
function localURL(text, origin) {
  const u = URL.parse(text);
  if (!u || u.username || u.password || !["http:", "ws:"].includes(u.protocol)) return false;
  const home = new URL(origin);
  return u.port === home.port && (u.hostname === home.hostname ||
    /^[a-z0-9][a-z0-9-]{0,62}(?:\.[a-f0-9]{32})?\.localhost$/.test(u.hostname));
}

function safeSwitches(commandLine, testing) {
  // Electron sets this switch before loading the launcher. Remove the
  // default before checking the effective flags or creating a window.
  commandLine.removeSwitch("allow-file-access-from-files");
  const forbidden = ["no-sandbox", "disable-web-security", "disable-site-isolation-trials", "allow-file-access-from-files",
    "ignore-certificate-errors", "proxy-server", "proxy-pac-url", "remote-debugging-pipe", "remote-debugging-address"];
  if (!testing) forbidden.push("remote-debugging-port");
  return !forbidden.some(flag => commandLine.hasSwitch(flag));
}

module.exports = { launchURL, offer, externalURL, localURL, safeSwitches };
