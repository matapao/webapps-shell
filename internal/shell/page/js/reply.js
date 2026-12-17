// Only the agent's reply gets formatting. HTML, links and tool input stay inert.
import { h } from "./dom.js";
export function replyText(source) {
    // A large transcript should remain readable without creating thousands of elements.
    if (source.length > 128 * 1024)
        return [source];
    let remaining = 1024;
    function inline(line) {
        const parts = [];
        let start = 0;
        for (const m of line.matchAll(/\*\*([^*\r\n]+)\*\*|`([^`\r\n]+)`/g)) {
            const end = m.index + m[0].length;
            // Longer runs of stars or backticks are outside this small syntax.
            if (line[m.index - 1] === m[0][0] || line[end] === m[0][0])
                continue;
            if (--remaining < 0)
                break;
            if (start < m.index)
                parts.push(line.slice(start, m.index));
            parts.push(m[1] ? h("strong", { text: m[1] }) : h("code", { text: m[2] }));
            start = end;
        }
        if (start < line.length)
            parts.push(line.slice(start));
        return parts;
    }
    const parts = [];
    const lines = source.split("\n");
    let list;
    for (let i = 0; i < lines.length; i++) {
        if (--remaining < 0)
            return [source];
        const line = lines[i] ?? "";
        if (/^[-*] \S/.test(line)) {
            if (!list) {
                list = h("ul");
                parts.push(list);
            }
            list.append(h("li", {}, inline(line.slice(2).replace(/\r$/, ""))));
            continue;
        }
        list = undefined;
        if (/^```[\w.+#-]*[ \t]*\r?$/.test(line)) {
            let end = i + 1;
            while (end < lines.length && !/^```[ \t]*\r?$/.test(lines[end] ?? ""))
                end++;
            if (end === lines.length) {
                parts.push(lines.slice(i).join("\n"));
                break;
            }
            parts.push(h("pre", {}, h("code", { text: lines.slice(i + 1, end).join("\n").replace(/\r$/, "") })));
            i = end;
        }
        else {
            parts.push(...inline(i + 1 < lines.length ? line + "\n" : line));
        }
    }
    return remaining < 0 ? [source] : parts;
}
