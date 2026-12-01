"""Lists a uiautomator dump (stdin) as "x,y [x] text": where to tap, and what is there."""
import re
import sys
import xml.etree.ElementTree as ET

data = sys.stdin.read().strip()
if not data.startswith("<?xml"):
    sys.exit("no screen text (a playing video does this): take a screenshot instead")
for n in ET.fromstring(data.encode()).iter("node"):
    text = n.get("text") or n.get("content-desc")
    if not text and n.get("class", "").endswith(("EditText", "CheckBox", "Switch")):
        text = "<" + n.get("class").split(".")[-1] + ">"
    if text:
        a = [int(v) for v in re.findall(r"\d+", n.get("bounds"))]
        mark = " [x]" if n.get("checked") == "true" else ""
        print(f"{(a[0] + a[2]) // 2},{(a[1] + a[3]) // 2}{mark} {text[:110]}")
