package com.siamdevcrew.mcm;

import static org.junit.jupiter.api.Assertions.*;

import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.attribute.FileTime;
import java.time.Duration;
import java.time.Instant;
import java.util.List;
import java.util.Map;
import java.util.UUID;
import java.util.logging.Logger;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.io.TempDir;

final class SnapshotStoreTest {
    @TempDir Path dir;

    @Test void writesReadsAndReplacesAtomically() throws Exception {
        SnapshotStore store = new SnapshotStore(dir.resolve("snapshots"), Logger.getAnonymousLogger());
        UUID id = UUID.fromString("069a79f4-44e9-4726-a5be-fca90e38aaf5");
        assertNull(store.read(id));
        store.save(id, Map.of("source", "snapshot", "name", "Notch", "slots", List.of(Map.of("slot", 0, "material", "DIAMOND_SWORD", "amount", 1))));
        store.save(id, Map.of("source", "snapshot", "name", "Notch", "captured_at", "2026-12-08T00:00:00Z", "slots", List.of()));
        store.close(); // waits for queued writes; the newest one wins
        var got = store.read(id);
        assertEquals("2026-12-08T00:00:00Z", got.get("captured_at").getAsString());
        assertEquals(0, got.getAsJsonArray("slots").size());
        try (var files = Files.list(dir.resolve("snapshots"))) {
            assertEquals(List.of(id + ".json"), files.map(p -> p.getFileName().toString()).toList(), "no temp files left");
        }
        // After close(), a save (e.g. a quit during shutdown) is written directly.
        store.save(id, Map.of("source", "snapshot", "name", "Late"));
        assertEquals("Late", store.read(id).get("name").getAsString());
        // Integers stay integers (a Map<String,Object> read would turn them into 1.0).
        store.write(id, Map.of("slots", List.of(Map.of("slot", 0, "amount", 1))));
        var slot = store.read(id).getAsJsonArray("slots").get(0).getAsJsonObject();
        assertEquals("1", slot.get("amount").toString());
        assertEquals("0", slot.get("slot").toString());
    }

    @Test void prunesSnapshotsOlderThanTheRetention() throws Exception {
        SnapshotStore store = new SnapshotStore(dir, Logger.getAnonymousLogger());
        UUID old = UUID.randomUUID(), fresh = UUID.randomUUID();
        store.write(old, Map.of("name", "old"));
        store.write(fresh, Map.of("name", "fresh"));
        Instant now = Instant.now();
        Files.setLastModifiedTime(dir.resolve(old + ".json"), FileTime.from(now.minus(Duration.ofDays(181))));
        assertEquals(1, store.prune(Duration.ofDays(180), now));
        assertNull(store.read(old));
        assertNotNull(store.read(fresh));
    }
}
