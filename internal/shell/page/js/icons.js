// Inline icons (24 x 24, stroked with currentColor). Trusted, static markup.
const svg = (body) => `<svg viewBox="0 0 24 24" width="20" height="20" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round">${body}</svg>`;
export const icons = {
    trash: svg('<path d="M3 6h18M9 6V3h6v3M5 6l1 14a1 1 0 0 0 1 1h10a1 1 0 0 0 1-1l1-14M10 10v7m4-7v7"/>'),
    creator: svg('<path d="M3.5 6.4 12 2l8.5 4.4L12 11z" fill="currentColor"/><path d="M3 11.8l9 4.7 9-4.7M3 17l9 4.7 9-4.7"/>'),
    desktop: svg('<rect x="2.5" y="4" width="19" height="13.5" rx="2"/><path d="M12 18v3m-4 0h8"/>'),
    tablet: svg('<rect x="4" y="2.5" width="16" height="19" rx="2.5"/><path d="M11 18h2"/>'),
    phone: svg('<rect x="6" y="2.5" width="12" height="19" rx="2.5"/><path d="M11 18h2"/>'),
    assistant: svg('<path d="M11 3.5l1.9 4.6 4.6 1.9-4.6 1.9L11 16.5l-1.9-4.6L4.5 10l4.6-1.9z"/><path d="M18 14.5l.9 2.1 2.1.9-2.1.9-.9 2.1-.9-2.1-2.1-.9 2.1-.9z"/>'),
    grid: svg('<rect x="4" y="4" width="6" height="6" rx="1.5"/><rect x="14" y="4" width="6" height="6" rx="1.5"/><rect x="4" y="14" width="6" height="6" rx="1.5"/><rect x="14" y="14" width="6" height="6" rx="1.5"/>'),
    reload: svg('<path d="M19.5 12a7.5 7.5 0 1 1-2.2-5.3"/><path d="M19.5 4.5v4h-4"/>'),
    // A gear.
    settings: svg('<path d="M18.65 9.24L18.88 9.87L21.36 10.39L21.36 13.61L18.88 14.13L18.65 14.76L18.37 15.36L19.76 17.48L17.48 19.76L15.36 18.37L14.76 18.65L14.13 18.88L13.61 21.36L10.39 21.36L9.87 18.88L9.24 18.65L8.64 18.37L6.52 19.76L4.24 17.48L5.63 15.36L5.35 14.76L5.12 14.13L2.64 13.61L2.64 10.39L5.12 9.87L5.35 9.24L5.63 8.64L4.24 6.52L6.52 4.24L8.64 5.63L9.24 5.35L9.87 5.12L10.39 2.64L13.61 2.64L14.13 5.12L14.76 5.35L15.36 5.63L17.48 4.24L19.76 6.52L18.37 8.64z"/><circle cx="12" cy="12" r="3"/>'),
    split: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="2"/><path d="M12 4.5v15"/>'),
    preview: svg('<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>'),
    fullscreen: svg('<path d="M4 9V4h5m6 0h5v5m0 6v5h-5M9 20H4v-5"/>'),
    exitFullscreen: svg('<path d="M4 9h5V4m6 0v5h5m0 6h-5v5m-6 0v-5H4"/>'),
    dots: svg('<path d="M5 12h.01M12 12h.01M19 12h.01" stroke-width="3.5"/>'),
    turn: svg('<path d="M5 10a7 7 0 1 1 7 9H4m4-4-4 4 4 4"/>'),
    // The layouts of a split, drawn as they lay the panes out.
    cols: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M12 4.5v15"/>'),
    rows: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M3.5 12h17"/>'),
    grid2: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M12 4.5v15M3.5 12h17"/>'),
    main: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="1.5"/><path d="M14 4.5v15M14 12h6.5"/>'),
    send: svg('<path d="M5 12h13"/><path d="m13 6 6 6-6 6"/>'),
    stop: svg('<rect x="7" y="7" width="10" height="10" rx="1.5" fill="currentColor" stroke="none"/>'),
    warn: svg('<path d="M12 4 2.8 19.5h18.4z"/><path d="M12 10v4.5"/><path d="M12 17.2v.1"/>'),
    info: svg('<circle cx="12" cy="12" r="8.5"/><path d="M12 11v5"/><path d="M12 8v.1"/>'),
    cross: svg('<path d="M6 6l12 12M18 6 6 18"/>'),
    newChat: svg('<path d="M12 5v14M5 12h14"/>'),
    // Another device, and its signal: remote devices on; struck through, off.
    remote: svg('<rect x="8" y="10" width="8" height="11" rx="1.5"/><path d="M8.5 6.5a5 5 0 0 1 7 0"/><path d="M5.8 3.8a8.8 8.8 0 0 1 12.4 0"/>'),
    remoteOff: svg('<rect x="8" y="10" width="8" height="11" rx="1.5"/><path d="M8.5 6.5a5 5 0 0 1 7 0"/><path d="M3.5 3.5l17 17"/>'),
    // A window with its right side as a panel.
    panel: svg('<rect x="3.5" y="4.5" width="17" height="15" rx="2"/><path d="M14.5 4.5v15"/>'),
    lock: svg('<rect x="5" y="10.5" width="14" height="9.5" rx="2"/><path d="M8 10.5V8a4 4 0 0 1 8 0v2.5"/>'),
    // Two sheets: a copy.
    copy: svg('<rect x="8.5" y="8.5" width="11" height="11" rx="2"/><path d="M15.5 8.5V6.5a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2"/>'),
    storage: svg('<rect x="3.5" y="4.5" width="17" height="5" rx="1.5"/><path d="M5 9.5v8.5a1.5 1.5 0 0 0 1.5 1.5h11a1.5 1.5 0 0 0 1.5-1.5V9.5"/><path d="M10 13.5h4"/>'),
    pencil: svg('<path d="M15.5 5.5l3 3L8 19H5v-3z"/><path d="M13.5 7.5l3 3"/>'),
    download: svg('<path d="M12 4v11"/><path d="m7 10 5 5 5-5"/><path d="M5 19.5h14"/>'),
    share: svg('<path d="M12 15V4"/><path d="m7 9 5-5 5 5"/><path d="M5 13v5.5A1.5 1.5 0 0 0 6.5 20h11a1.5 1.5 0 0 0 1.5-1.5V13"/>'),
    // GitHub's mark (Octicons, MIT), filled: where WebApps' own code is.
    github: '<svg viewBox="0 0 16 16" width="20" height="20" fill="currentColor"><path d="M8 0c4.42 0 8 3.58 8 8a8.013 8.013 0 0 1-5.45 7.59c-.4.08-.55-.17-.55-.38 0-.27.01-1.13.01-2.2 0-.75-.25-1.23-.54-1.48 1.78-.2 3.65-.88 3.65-3.95 0-.88-.31-1.59-.82-2.15.08-.2.36-1.02-.08-2.12 0 0-.67-.22-2.2.82-.64-.18-1.32-.27-2-.27-.68 0-1.36.09-2 .27-1.53-1.03-2.2-.82-2.2-.82-.44 1.1-.16 1.92-.08 2.12-.51.56-.82 1.28-.82 2.15 0 3.06 1.86 3.75 3.64 3.95-.23.2-.44.55-.51 1.07-.46.21-1.61.55-2.33-.66-.15-.24-.6-.83-1.23-.82-.67.01-.27.38.01.53.34.19.73.9.82 1.13.16.45.68 1.31 2.69.94 0 .67.01 1.3.01 1.49 0 .21-.15.45-.55.38A7.995 7.995 0 0 1 0 8c0-4.42 3.58-8 8-8Z"/></svg>',
    qr: svg('<rect x="4" y="4" width="6" height="6" rx="1"/><rect x="14" y="4" width="6" height="6" rx="1"/><rect x="4" y="14" width="6" height="6" rx="1"/><path d="M14 14h2.5v2.5M20 14v.01M14 20h.01M17 17.5V20h3v-2.5"/>'),
    // A square with a plus: added to the home screen.
    addHome: svg('<rect x="4" y="4" width="16" height="16" rx="4.5"/><path d="M12 8.5v7"/><path d="M8.5 12h7"/>'),
};
