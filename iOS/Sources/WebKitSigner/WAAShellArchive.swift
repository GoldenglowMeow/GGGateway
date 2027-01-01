import Foundation

/// WebKit can load a child document from a WebArchive by its URL. Keep both
/// documents local and immutable. No network response or user HTML goes here.
enum WAAShellArchive {
    static let mimeType = "application/x-webarchive"
    static let frameURL = "https://aistudio.google.com/app/_/bscframe"
    private static let frame = """
    <!DOCTYPE html><html><head>
    <meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-eval'; require-trusted-types-for 'script'; object-src 'none'; base-uri 'none'; form-action 'none'">
    <meta name="gg-local-frame" content="1">
    </head><body></body></html>
    """

    static func data(for url: URL) throws -> Data {
        func resource(_ url: String, _ html: String, name: String = "") -> [String: Any] {
            ["WebResourceURL": url, "WebResourceData": Data(html.utf8), "WebResourceMIMEType": "text/html",
             "WebResourceTextEncodingName": "UTF-8", "WebResourceFrameName": name]
        }
        let archive: [String: Any] = [
            "WebMainResource": resource(url.absoluteString, WAAShellBridge.shellHTML),
            "WebSubframeArchives": [
                ["WebMainResource": resource(frameURL, frame, name: frameURL)]
            ]
        ]
        return try PropertyListSerialization.data(fromPropertyList: archive, format: .binary, options: 0)
    }

    // Test the same dynamic frame insertion as the VM. Successfully loading the
    // outer document alone does not establish subframe support or same-origin access.
    static let probe = """
    if (location.origin !== "https://aistudio.google.com" || !document.getElementById("gg-prompt-input")) return false;
    const child = document.createElement("iframe");
    child.hidden = true;
    return await new Promise(resolve => {
        const finish = ok => {
            clearTimeout(timer);
            child.onload = child.onerror = null;
            child.remove();
            resolve(ok);
        };
        const timer = setTimeout(() => finish(false), 1500);
        child.onerror = () => finish(false);
        child.onload = () => {
            const doc = child.contentDocument;
            finish(!!doc && doc.URL === frameURL && !!doc.querySelector('meta[name="gg-local-frame"][content="1"]'));
        };
        child.src = frameURL;
        document.body.appendChild(child);
    });
    """
}
