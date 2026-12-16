// A sealed invitation includes its key in the fragment. Render the whole link on this device.
import { renderSVG } from "uqr";

export function qrImage(text: string): string {
  const svg = renderSVG(text, { ecc: "M", border: 4, pixelSize: 1, whiteColor: "none", blackColor: "#101628" });
  return "data:image/svg+xml," + encodeURIComponent(svg);
}
