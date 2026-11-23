// Draws the web app's icons from Icon/icon.svg, Icon/tile.svg and Icon/favicon.svg into web/static:
// swift Icon/render.swift
//
// Each size is drawn from the vector rather than scaled down from the largest. icon-maskable is icon.svg's whole
// 108-unit canvas, which Android crops as it crops an adaptive icon. icon-192, icon-512 and icon-1024 are tile.svg,
// the same ground with the symbol larger, for what shows an icon whole: a browser, and a Mac's Dock, for which Safari
// takes the largest; apple-touch-icon is tile.svg at iOS's 180 px, which Safari takes for Add to Home Screen and rounds
// itself. favicon is the tab icon: the symbol alone on a transparent ground.
import AppKit

let root = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
let out = root.appendingPathComponent("web/static")

func load(_ name: String) -> NSImage {
    let file = root.appendingPathComponent("Icon/\(name)")
    guard let art = NSImage(contentsOf: file), art.isValid else { fatalError("Can't read \(file.path)") }
    return art
}

/** A [px] square PNG [name] of [art], showing [units] of its [canvas] units around the middle; [opaque] PNGs have
    no alpha channel. */
func render(_ art: NSImage, canvas: CGFloat, _ px: Int, _ name: String, units: CGFloat, opaque: Bool = true) {
    let info = opaque ? CGImageAlphaInfo.noneSkipLast.rawValue : CGImageAlphaInfo.premultipliedLast.rawValue
    guard let c = CGContext(data: nil, width: px, height: px, bitsPerComponent: 8, bytesPerRow: 0,
                            space: CGColorSpace(name: CGColorSpace.sRGB)!, bitmapInfo: info) else { fatalError("No context") }
    c.interpolationQuality = .high
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(cgContext: c, flipped: false)
    let unit = CGFloat(px) / units, edge = (canvas - units) / 2 * unit
    art.draw(in: CGRect(x: -edge, y: -edge, width: canvas * unit, height: canvas * unit))
    NSGraphicsContext.restoreGraphicsState()
    guard let image = c.makeImage(), let dest = CGImageDestinationCreateWithURL(out.appendingPathComponent(name) as CFURL,
                                                                               "public.png" as CFString, 1, nil) else { fatalError("No PNG") }
    CGImageDestinationAddImage(dest, image, nil)
    guard CGImageDestinationFinalize(dest) else { fatalError("Couldn't write \(name)") }
}

let icon = load("icon.svg"), tile = load("tile.svg"), favicon = load("favicon.svg")
render(tile, canvas: 72, 192, "icon-192.png", units: 72)
render(tile, canvas: 72, 512, "icon-512.png", units: 72)
render(tile, canvas: 72, 1024, "icon-1024.png", units: 72)
render(icon, canvas: 108, 512, "icon-maskable-512.png", units: 108)
render(tile, canvas: 72, 180, "apple-touch-icon.png", units: 72)
render(favicon, canvas: 24, 64, "favicon.png", units: 24, opaque: false)
print("Wrote 6 icons to \(out.path)")
