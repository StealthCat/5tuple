"""Render the offline design and exercise its navigation with Playwright."""
from pathlib import Path
from playwright.sync_api import sync_playwright

root = Path(__file__).resolve().parent
out = root / "screens"
out.mkdir(exist_ok=True)
errors = []
with sync_playwright() as p:
    browser = p.chromium.launch(channel="chrome")
    page = browser.new_page(reduced_motion="reduce")
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.on("request", lambda request: errors.append(request.url)
            if not request.url.startswith(("file:", "data:")) else None)

    def load(width, query=""):
        page.set_viewport_size({"width": width, "height": 844 if width < 600 else 960})
        page.goto((root / "index.html").as_uri() + "?" + query)
        page.wait_for_selector("h1", timeout=2500)
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), (width, query)
        assert not errors, errors

    def snap(name):
        page.screenshot(path=out / (name + ".png"), full_page=True)

    for device, width in [("desktop", 1440), ("phone", 390)]:
        for theme in ["light", "dark"]:
            for view in ["overview", "investigate", "device"]:
                query = f"theme={theme}&view={view}"
                load(width, query + ("&range=peak" if view == "investigate" else ""))
                snap(f"{view}-{device}-{theme}")
        load(width, "study=ledger")
        snap(f"ledger-{device}")
    for variant, query in [("degraded", "health=degraded"), ("empty", "health=empty"),
                           ("aggregate", "mode=aggregate")]:
        load(1440, query)
        snap(variant)

    for width in [320, 375, 600, 720, 901, 1120, 1280]:
        for query in ["", "view=device", "view=investigate", "study=ledger",
                      "health=degraded", "health=empty", "mode=aggregate"]:
            load(width, query)
    for width in [390, 1440]:
        load(width, "view=unknown")
        assert page.inner_text("h1") == "Network overview"
        # An unrelated button must leave the current view and device untouched.
        for action in ["constructor", "unknown", "device-999", "device-0-extra", None]:
            page.evaluate("""action => {
                const button = document.createElement('button');
                if (action !== null) button.dataset.action = action;
                document.body.append(button);
                button.click();
                button.remove();
            }""", action)
            assert page.inner_text("h1") == "Network overview"
            assert not errors, errors
        def click(action):
            page.locator(f'[data-action="{action}"]').first.click(timeout=2000)

        page.locator('[data-action="peak"]').focus()
        page.keyboard.press("Enter")
        assert "13:40" in page.inner_text(".range")
        assert "63%" in page.inner_text(".notice")
        page.locator('button.flow[data-action="device-0"]').first.click()
        assert page.inner_text("h1") == "Studio Mac"
        assert "13:40" in page.inner_text(".range")
        assert page.inner_text(".total strong") == "179,852"
        click("flows")
        assert page.locator("button.flow").count() == 4
        click("clear")
        assert page.locator("button.flow").count() == 10
        click("protocol")
        page.locator('[data-value="UDP"]').click()
        assert page.locator("button.flow").count() == 4
        click("theme")
        assert "dark" in page.get_attribute("body", "class")
        click("settings")
        page.locator('[data-value="aggregate"]').click()
        page.keyboard.press("Escape")
        assert not page.locator("dialog").is_visible()
        page.locator('[data-action="settings"]:focus').wait_for(timeout=1500)
        assert "Aggregate only" in page.inner_text("main")
        for view in ["devices", "investigate"]:
            click(view)
            assert "Aggregate data only" in page.inner_text("main")
            assert "Studio Mac" not in page.inner_text("main")
        load(width, "health=degraded")
        assert page.locator(".lost").count() == 4
        assert page.locator(".gap").count() == 1
        load(width, "health=empty")
        assert not page.locator(".plot").count()
    assert not errors, errors
    browser.close()
print("17 screenshots, responsive checks and synthetic journeys passed.")
