"""The tracked Wiki snapshot must replace an older local catalog on startup."""
import json
import tempfile
import unittest
from contextlib import ExitStack, closing
from pathlib import Path
from unittest.mock import patch

import app


class WikiSnapshotTest(unittest.TestCase):
    def test_startup_sync_restores_current_ratings(self):
        work = app.ROOT / "work"
        work.mkdir(exist_ok=True)
        with tempfile.TemporaryDirectory(dir=work) as directory:
            with patch.object(app, "DB", Path(directory) / "wtstat.sqlite3"):
                app.sync_bundled_wiki()
                with closing(app.db()) as connection:
                    count = connection.execute("SELECT COUNT(*) FROM wiki_vehicles").fetchone()[0]
                    self.assertGreaterEqual(count, 3333)
                    connection.execute("UPDATE wiki_vehicles SET br_rb=14.7 "
                                       "WHERE vehicle_id='ef_2000a_aesa'")
                    connection.commit()
                app.sync_bundled_wiki()
                catalog = app.wiki_catalog()
                self.assertEqual(catalog["ef_2000a_aesa"]["br_rb"], 15.3)
                self.assertEqual(app.vehicle("j_35")["name"], "J-35")
                self.assertEqual(catalog["j_35"]["br_rb"], 15.3)
                self.assertEqual(catalog["j_35"]["br_ground_rb"], 14.3)
                self.assertEqual(catalog["j_35"]["br_ground_sb"], 14.0)
                self.assertEqual(catalog["j_10c"]["br_rb"], 15.0)
                self.assertEqual(catalog["j_10c"]["br_ground_rb"], 14.0)
                self.assertEqual(app.mrank_to_br(43), 15.3)
                self.assertEqual(app.mrank_to_br(40), 14.3)
                self.assertIsNone(catalog["cn_vn_20"]["br_ground_rb"])
                self.assertEqual(app.mrank_to_br(36), 13.0)
                self.assertEqual(app.mrank_to_br(38), 13.7)
                self.assertEqual(app.mrank_to_br(39), 14.0)
                self.assertIsNone(app.mrank_to_br(None))
        app.wiki_catalog.cache_clear()

    def test_cached_f15ex_queries_use_updated_catalog(self):
        sid = "f15e000000000001"
        data = {"start_utc": "2026-11-12T15:00:00+00:00", "game_mode": "realistic",
                "battle_group": "aircraft", "battle_log_version": 4, "battle_log": [],
                "players": [{"uid": "123", "team": 1, "auto_squad": True,
                             "configured": [{"code": "f_15ex", "name": "f_15ex",
                                             "country": None, "mrank": 42}]}]}
        work = app.ROOT / "work"
        work.mkdir(exist_ok=True)
        self.addCleanup(app.wiki_catalog.cache_clear)
        with tempfile.TemporaryDirectory(dir=work) as directory, ExitStack() as connections:
            root = Path(directory)
            open_db = app.db
            with (patch.object(app, "DB", root / "wtstat.sqlite3"),
                  patch.object(app, "REPLAYS", root / "replays"),
                  patch.object(app, "db", side_effect=lambda: connections.enter_context(closing(open_db()))),
                  patch.object(app, "request", side_effect=AssertionError("cache lookup must stay local"))):
                app.sync_bundled_wiki()
                with closing(app.db()) as connection:
                    connection.execute("INSERT INTO match_stats VALUES (?,?,0)", (sid, json.dumps(data)))
                    connection.commit()
                stats = app.match_statistics(sid)["players"][0]
                self.assertEqual((stats["lineup_country"], stats["max_br"]), ("美国", 15.0))
                self.assertEqual(stats["configured_vehicles"][0]["name"], "F-15EX")

                with closing(app.db()) as connection:
                    connection.execute("INSERT INTO matches VALUES (?,?,0)", (sid, json.dumps(data)))
                    connection.commit()
                detail = app.detail(sid)["players"][0]
                vehicle = detail["configured"][0]
                self.assertEqual((vehicle["name"], vehicle["country"], vehicle["mrank"]),
                                 ("F-15EX", "美国", 42))


if __name__ == "__main__":
    unittest.main()
