"""Inspect the Windows prototype's PDF against the v0.1.0 handbook cases."""

import argparse
import hashlib
import json
import re
from pathlib import Path

import pymupdf
from pypdf import PdfReader
from pypdf.generic import ArrayObject, DictionaryObject, IndirectObject


MM_PER_POINT = 25.4 / 72
LAST_LINE = "配布記録を閉じます。手順は以上です。"
OUTLINE = [(1, "配布手順書", 1), (2, "事前準備", 1), (3, "確認", 1),
           (2, "配布手順", 2), (3, "確認", 2)]


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def inspect_page(page, pdf_page, design):
    media = pdf_page.mediabox
    crop = pdf_page.cropbox
    unit = pdf_page.user_unit
    width, height = (float(size) * unit * MM_PER_POINT for size in (media.width, media.height))
    dw, dh = width - design["widthMM"], height - design["heightMM"]
    return {
        "mediaBox": list(map(float, media)), "cropBox": list(map(float, crop)),
        "userUnit": unit, "widthMM": width, "heightMM": height,
        "expectedMM": [design["widthMM"], design["heightMM"]], "errorMM": [dw, dh],
        "sizeOK": max(abs(width - 210), abs(dw), abs(dh)) <= 0.5,
        "hasSectionHeading": bool(page.search_for(design["headings"][0]["title"])),
        "finalLineRectsPt": [list(r) for r in page.search_for(LAST_LINE) if page.rect.contains(r)],
    }


def named_or_explicit(reader, target):
    if target is None:
        return {}
    dest = target.get_object()
    if not isinstance(dest, ArrayObject):
        named = reader.named_destinations.get(str(dest))
        if named is None:
            return {"name": str(dest)}
        dest = named.dest_array
    if len(dest) < 4 or dest[1] != "/XYZ" or dest[3] is None:
        return {"type": str(dest[1])}
    page_no = reader.get_page_number(dest[0].get_object())
    page = reader.pages[page_no]
    return {"page": page_no + 1, "topPt": (float(page.mediabox.top) - float(dest[3])) * page.user_unit}


def inspect_navigation(doc, reader, designs):
    headings = [dict(h, page=p["number"]) for p in designs for h in p["headings"]]
    toc = doc.get_toc(simple=False)
    outline = []
    for (level, title, number, dest), expected in zip(toc, headings):
        pt = dest.get("to")
        delta = pt.y - expected["top"] if pt is not None else None
        outline.append({"level": level, "title": title, "page": number,
                        "topPt": pt.y if pt is not None else None,
                        "expectedTopPt": expected["top"], "lineHeightPt": expected["lineHeight"],
                        "errorPt": delta, "ok": number == expected["page"] and delta is not None
                        and abs(delta) <= expected["lineHeight"]})
    links = []
    for ref in reader.pages[0].get("/Annots", []):
        annot = ref.get_object()
        if annot.get("/Subtype") != "/Link":
            continue
        action = annot.get("/A", {})
        target = annot.get("/Dest") or (action.get("/D") if action.get("/S") == "/GoTo" else None)
        links.append(dict(named_or_explicit(reader, target), dest=str(target),
                          rect=list(map(float, annot["/Rect"]))))
    target = next((h for h in headings if h["page"] == 2 and h["id"] == "user-content-確認-1"), None)
    link_ok = bool(target and links and designs[0]["links"])
    for link in links:
        if not target or "topPt" not in link:
            link_ok = False
            continue
        link["errorPt"] = link["topPt"] - target["top"]
        link_ok &= link["page"] == 2 and abs(link["errorPt"]) <= target["lineHeight"]
    hierarchy = [(level, title, number) for level, title, number, _ in toc]
    return {"outline": outline, "links": links, "ok": hierarchy == OUTLINE and
            len(outline) == len(headings) and all(h["ok"] for h in outline) and link_ok}


def between(text, start, end):
    begin = text.find(start)
    last = text.find(end, begin + len(start)) if begin >= 0 else -1
    return text[begin:last + len(end)] if last >= 0 else None


def inspect_font(doc, reader, xref, name):
    font = IndirectObject(xref, 0, reader).get_object()
    result = {"name": name, "type": str(font["/Subtype"]), "toUnicode": bool(font["/ToUnicode"].get_data())
              if "/ToUnicode" in font else False}
    if font["/Subtype"] != "/Type3":
        result["embeddedBytes"] = len(doc.extract_font(xref)[3])
        return result
    # Type 3 glyphs are PDF drawing programs. Verify the encoded glyphs and
    # the row drawings and embedded native font programs that they invoke.
    procs = font["/CharProcs"]
    names = [v for v in font["/Encoding"]["/Differences"] if isinstance(v, str)]
    programs = [procs[n].get_data() for n in names if n in procs]
    xobjects = font["/Resources"]["/XObject"]
    rows = {m.decode("ascii") for p in programs for m in re.findall(rb"(/Row\d+)\s+Do\b", p)}
    native = set()
    for row in rows:
        form = xobjects[row]
        used = re.findall(rb"(/[^\s/]+)\s+[\d.]+\s+Tf\b", form.get_data())
        for key in used:
            native.add(form["/Resources"]["/Font"].raw_get(key.decode("ascii")).idnum)
    ready = (len(programs) == int(font["/LastChar"]) - int(font["/FirstChar"]) + 1
             and all(programs) and bool(rows) and bool(native)
             and all(doc.extract_font(ref)[3] for ref in native))
    result.update(charProcCount=len(programs), rowCount=len(rows), nativeFontXrefs=sorted(native),
                  embeddedBytes=sum(map(len, programs)) if ready else 0)
    return result


def inspect_static(reader):
    pending = [reader.trailer["/Root"]]
    seen = set()
    features = set()
    annotations = [str(ref.get_object().get("/Subtype")) for page in reader.pages
                   for ref in page.get("/Annots", [])]
    while pending:
        obj = pending.pop()
        if isinstance(obj, IndirectObject):
            key = (obj.idnum, obj.generation)
            if key in seen:
                continue
            seen.add(key)
            obj = obj.get_object()
        if isinstance(obj, DictionaryObject):
            features.update(set(obj).intersection({"/AcroForm", "/JS", "/JavaScript", "/AA", "/XFA"}))
            if obj.get("/Subtype") in ("/Widget", "/RichMedia", "/Screen"):
                features.add(str(obj["/Subtype"]))
            if obj.get("/S") in ("/JavaScript", "/Launch", "/SubmitForm", "/ImportData", "/Rendition"):
                features.add(str(obj["/S"]))
            pending.extend(obj.values())
        elif isinstance(obj, ArrayObject):
            pending.extend(obj)
    return {"annotations": annotations, "interactiveFieldsOrScripts": sorted(features), "ok": not features}


def inspect_text(doc, reader, expected, design):
    page = doc[1]
    fonts = [inspect_font(doc, reader, xref, name) for xref, _, _, name, *_ in page.get_fonts()]
    text = page.get_text()
    other_text = reader.pages[1].extract_text()
    code = "\n".join(expected["code_lines"])
    command = between(text, "Write-Output", "COMMAND_END'")
    copied_code = between(text, "def format_entry", 'return "empty"')
    tokens = ("照合台帳", "format_entry", "COMMAND_END", "CODE_END")
    counts = {token: len(page.search_for(token)) for token in tokens}
    sources = [block["source"] for block in design["code"]]
    return {"fonts": fonts, "hits": counts, "text": text, "pypdfText": other_text,
            "japanesePyMuPDF": between(text, "照合台帳", "。"),
            "japanesePypdf": between(other_text, "照合台帳", "。"),
            "command": command, "code": copied_code,
            "commandExact": command == expected["command"], "codeExact": copied_code == code,
            "pypdfCommandExact": expected["command"] in other_text, "pypdfCodeExact": code in other_text,
            "htmlMatchesSource": sources == [expected["command"] + "\n", code + "\n"],
            "ok": bool(fonts) and all(f["embeddedBytes"] and f["toUnicode"] for f in fonts)
            and all(n == 1 for n in counts.values()) and expected["japanese"] in text
            and command is not None and copied_code is not None}


def compare_paste(folder, expected, pdf_hash):
    environment = json.loads((folder / "environment.json").read_text(encoding="utf-8-sig"))
    matched_pdf = environment["sha256"].lower() == pdf_hash
    samples = {}
    for key, original in (("japanese", expected["japanese"]), ("command", expected["command"]),
                          ("code", "\n".join(expected["code_lines"]))):
        pasted = (folder / f"{key}-paste.txt").read_bytes().decode("utf-8")
        clipboard = (folder / f"{key}-clipboard.txt").read_bytes().decode("utf-8")
        samples[key] = {"expected": original, "clipboard": clipboard, "paste": pasted,
                        "exact": pasted.replace("\r\n", "\n") == original,
                        "clipboardEqualsPaste": clipboard == pasted}
    return {"environment": environment, "matchedPDF": matched_pdf, "samples": samples,
            "ok": matched_pdf and all(s["exact"] and s["clipboardEqualsPaste"] for s in samples.values())}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("pdf", "layout", "expected", "out"):
        parser.add_argument("--" + name, type=Path, required=True)
    parser.add_argument("--reader-results", type=Path, help="Compare the viewer clipboard and paste evidence")
    args = parser.parse_args()
    designs = json.loads(args.layout.read_text(encoding="utf-8-sig"))["pages"]
    expected = json.loads(args.expected.read_text(encoding="utf-8-sig"))
    reader = PdfReader(args.pdf)
    with pymupdf.open(args.pdf) as doc:
        pages = [inspect_page(page, reader.pages[i], design)
                 for i, (page, design) in enumerate(zip(doc, designs))]
        dimensions_ok = (len(doc) == len(designs) == 2 and all(p["sizeOK"] and p["hasSectionHeading"] for p in pages)
                         and abs(pages[0]["heightMM"] - 297) <= 0.5 and pages[1]["heightMM"] > 297
                         and bool(pages[1]["finalLineRectsPt"]))
        nav = inspect_navigation(doc, reader, designs) if len(doc) else {"ok": False}
        content = inspect_text(doc, reader, expected, designs[1]) if min(len(doc), len(designs)) >= 2 else {"ok": False}
        report = {"pdf": args.pdf.name, "sha256": digest(args.pdf), "layoutSha256": digest(args.layout),
                  "pageCount": len(doc), "pages": pages, "dimensionsOK": dimensions_ok,
                  "navigation": nav, "content": content, "static": inspect_static(reader)}
    if args.reader_results:
        report["viewerPaste"] = compare_paste(args.reader_results, expected, report["sha256"])
    args.out.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(f"{args.pdf.name}: {len(reader.pages)} pages, dimensions={dimensions_ok}, T02={nav['ok']}, T04={content['ok']}")
    if args.reader_results:
        print(f"T05 paste={report['viewerPaste']['ok']}")
    return 0 if (dimensions_ok and nav["ok"] and content["ok"] and report["static"]["ok"]
                 and report.get("viewerPaste", {}).get("ok", True)) else 1


if __name__ == "__main__":
    raise SystemExit(main())
