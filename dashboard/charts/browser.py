"""Run from the checkout with Playwright and Chrome. --update replaces baselines."""
import hashlib
import json
import statistics
import sys
from pathlib import Path
from playwright.sync_api import sync_playwright

root = Path(__file__).resolve().parent
shots = root / "screenshots"
shots.mkdir(exist_ok=True)
errors = []
manifest = shots / "snapshots.json"
baselines = {} if "--update" in sys.argv else json.loads(manifest.read_text())
with sync_playwright() as p:
    browser = p.chromium.launch(channel="chrome", args=["--disable-gpu"])
    print("Chrome", browser.version)
    for width in (1440, 390):
        page = browser.new_page(viewport={"width": width, "height": 960},
                                has_touch=True, reduced_motion="reduce")
        page.set_default_timeout(3000)
        page.on("pageerror", lambda error: errors.append(str(error)))
        page.on("request", lambda r: errors.append(r.url) if not r.url.startswith("file:") else None)
        page.goto((root / "index.html").as_uri())
        plot = page.locator(".fc-plot")
        plot.wait_for()
        session = page.context.new_cdp_session(page)
        for dataset in ("day", "month"):
            page.click("#" + dataset)
            for theme in ("light", "dark"):
                page.select_option("select", theme)
                assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
                page.mouse.move(0, 0)
                # Compare SVG geometry and resolved theme styles before GPU/CPU
                # rasterization. PNGs are human review evidence only.
                name = f"{dataset}-{width}-{theme}"
                model = plot.evaluate("""el => {
                  const styles = selector => {
                    const s = getComputedStyle(el.querySelector(selector));
                    return [s.fill,s.stroke,s.strokeWidth,s.strokeDasharray,s.stopColor];
                  };
                  return {
                    svg: el.querySelector('svg').innerHTML,
                    styles: ['text','.fc-line','.fc-prior','.fc-grid','stop','circle'].map(styles),
                    background: getComputedStyle(el.parentNode).backgroundColor
                  };
                }""")
                model["svg"] = hashlib.sha256(model["svg"].replace("\\r\\n", "\\n").encode()).hexdigest()
                if "--update" in sys.argv:
                    baselines[name] = model
                    page.screenshot(path=shots / (name+".png"), full_page=True, animations="disabled")
                else:
                    assert model == baselines[name], name
            session.send("HeapProfiler.collectGarbage")
            baseline = session.send("Runtime.getHeapUsage")["usedSize"]
            samples = page.evaluate("""month => {
              const samples = [];
              for (let i=0; i<21; i++) {
                const start = performance.now();
                show(month);
                document.querySelector('.fc-line').getBoundingClientRect();
                samples.push(performance.now()-start);
              }
              return samples.slice(1);
            }""", dataset == "month")
            session.send("HeapProfiler.collectGarbage")
            heap = session.send("Runtime.getHeapUsage")["usedSize"]
            print(width, dataset, "median ms", round(statistics.median(samples), 2),
                  "heap KiB", round(heap/1024), "change KiB", round((heap-baseline)/1024))
            assert page.locator(".fc-line").first.get_attribute("d").count("M") == 3
            assert "Sampled" in page.inner_text(".fc-read")
            plot.press("Home")
            first = plot.get_attribute("aria-valuetext")
            plot.press("ArrowRight")
            assert first != plot.get_attribute("aria-valuetext")
            plot.press("Enter")
            plot.press("PageUp")
            plot.press("Enter")
            assert plot.get_attribute("aria-valuemax") == "12"
            plot.press("Escape")
            plot.press("End")
            assert "Partial" in plot.get_attribute("aria-valuetext")
            page.click("summary")
            page.locator("tbody tr").first.wait_for()
            assert page.locator("tbody tr").count() == 12
            page.click(".fc-next")
            assert "13–24" in page.inner_text("details span")
            page.click("summary")
            plot.scroll_into_view_if_needed()
            box = plot.bounding_box()
            def at(f):
                return box["x"] + box["width"]*f, box["y"] + 100
            page.touchscreen.tap(*at(.5))
            assert "Partial" not in plot.get_attribute("aria-valuetext")
            tap = plot.get_attribute("aria-valuenow")
            page.tap(".fc-start")
            page.touchscreen.tap(*at(.7))
            page.tap(".fc-start")
            assert page.locator(".fc-reset").is_enabled()
            page.click(".fc-reset")
            page.mouse.move(*at(.35))
            assert tap != plot.get_attribute("aria-valuenow")
            page.mouse.down()
            page.mouse.move(*at(.65), steps=5)
            page.mouse.up()
            assert page.locator(".fc-reset").is_enabled()
            page.click(".fc-reset")
            assert not page.locator(".fc-reset").is_enabled()
            assert not errors, errors
        page.evaluate("""() => {
          chart.destroy();
          chart = FlowChart.mount(document.querySelector('#history'), [
            {end:1000, seconds:1, records:0},
            {end:3000, seconds:1, records:10000000}
          ], '<b>'+'LongLabel'.repeat(40));
        }""")
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        assert not page.locator("h2 b").count()
        plot.press("Home")
        assert "0 records/s" in plot.get_attribute("aria-valuetext")
        plot.press("ArrowRight")
        assert "Missing" in plot.get_attribute("aria-valuetext")
        assert "Unknown" in page.inner_text(".fc-read")
        plot.press("Enter")
        plot.press("Enter")
        assert page.inner_text(".fw-total") == "Unknown"
        assert page.locator(".fc-line").first.get_attribute("d") == ""
        plot.press("Escape")
        plot.press("End")
        assert "10,000,000 records/s" in plot.get_attribute("aria-valuetext")
        page.evaluate("() => { chart.destroy(); chart = FlowChart.mount(document.querySelector('#history'), []); }")
        assert "No windows received" in page.inner_text("#history")
        page.close()
    browser.close()
assert not errors, errors
if "--update" in sys.argv:
    manifest.write_text(json.dumps(baselines, indent=2) + "\n")
print("Browser checks passed")
