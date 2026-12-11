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
