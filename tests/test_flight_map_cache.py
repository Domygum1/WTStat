from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

import app as site


class FlightMapCacheTests(unittest.TestCase):
    def test_hd_image_has_a_different_url_from_its_thumbnail(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(site, "REPLAY_MAP_IMAGES", Path(directory)),
            patch.object(site.FLIGHT_MAP_CACHE, "generating", return_value=True),
        ):
            level = "avg_northern_india"
            fallback = site.flight_map_metadata(level)
            self.assertEqual(fallback["detail"], "thumb")
            self.assertTrue(fallback["generating"])

            (Path(directory) / f"{level}.webp").touch()
            upgraded = site.flight_map_metadata(level)
            self.assertEqual(upgraded["detail"], "high")
            self.assertNotEqual(fallback["image"], upgraded["image"])

    def test_tactical_upgrade_keeps_calibrated_bounds_and_exposes_buildings(self):
        with (
            TemporaryDirectory() as directory,
            patch.object(site, "REPLAY_MAP_IMAGES", Path(directory)),
            patch.object(site.FLIGHT_MAP_CACHE, "generating", return_value=False),
        ):
            level = "avg_normandy"
            tactical = f"{level}_tankmap"
            cache = Path(directory)
            (cache / f"{tactical}.webp").touch()
            first = site.flight_map_metadata(level, ground=True)
            self.assertTrue(first["tactical"])
            self.assertNotIn("buildings", first)

            (cache / f"{tactical}.buildings.json").write_text("[]", encoding="ascii")
            fallback = site.flight_map_metadata(level, ground=True)
            self.assertEqual(fallback["buildings"], f"/flight-map/{tactical}/buildings?v=1")

            (cache / f"{tactical}.tactical.webp").touch()
            site.building_cache_path(cache, tactical).write_text("[]", encoding="ascii")
            upgraded = site.flight_map_metadata(level, ground=True)
            self.assertEqual(first["bounds"], upgraded["bounds"])
            self.assertNotEqual(first["image"], upgraded["image"])
            self.assertEqual(upgraded["buildings"], f"/flight-map/{tactical}/buildings?v=2")
