package com.siamdevcrew.mcm;

import com.google.gson.Gson;
import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import java.io.IOException;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.attribute.FileTime;
import java.time.Duration;
import java.time.Instant;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.TimeUnit;
import java.util.logging.Logger;

/**
 * Offline inventory snapshots: one JSON file per player UUID, written atomically (temp file + move)
 * by a single background writer so writes for one player never interleave. Read-only to the API.
 * Snapshots not refreshed for the retention period are deleted by {@link #prune}.
 */
final class SnapshotStore {
    private static final Gson GSON = new Gson();
    private final Path dir;
    private final Logger log;
    private final ExecutorService writer = Executors.newSingleThreadExecutor(r -> {
        Thread t = new Thread(r, "MineCManagerBridge-snapshots");
        t.setDaemon(true);
        return t;
    });

    SnapshotStore(Path dir, Logger log) throws IOException {
        this.dir = Files.createDirectories(dir);
        this.log = log;
    }

    private Path file(UUID uuid) {
        return dir.resolve(uuid + ".json");
    }

    /** Queues a write; the snapshot was collected on the main thread. */
    void save(UUID uuid, Map<String, Object> snapshot) {
        try {
            writer.execute(() -> write(uuid, snapshot));
        } catch (java.util.concurrent.RejectedExecutionException e) {
            write(uuid, snapshot); // shutting down: quit events after close() still get saved
        }
    }

    /** Writes now, on the calling thread (plugin disable, when tasks can no longer be scheduled). */
    void write(UUID uuid, Map<String, Object> snapshot) {
        try {
            Path tmp = Files.createTempFile(dir, "." + uuid, ".tmp");
            try {
                Files.writeString(tmp, GSON.toJson(snapshot), StandardCharsets.UTF_8);
                try {
                    Files.move(tmp, file(uuid), StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
                } catch (AtomicMoveNotSupportedException e) {
                    Files.move(tmp, file(uuid), StandardCopyOption.REPLACE_EXISTING);
                }
            } finally {
                Files.deleteIfExists(tmp);
            }
        } catch (IOException e) {
            log.warning("Inventory snapshot of " + uuid + " not saved: " + e.getMessage());
        }
    }

    /** The newest snapshot (numbers kept as written), or null when there is none. */
    JsonObject read(UUID uuid) throws IOException {
        Path f = file(uuid);
        if (!Files.isRegularFile(f)) return null;
        return JsonParser.parseString(Files.readString(f, StandardCharsets.UTF_8)).getAsJsonObject();
    }

    /** Deletes snapshots (and stale temp files) not written for longer than {@code keep}. */
    int prune(Duration keep, Instant now) throws IOException {
        int removed = 0;
        try (var files = Files.list(dir)) {
            for (Path f : (Iterable<Path>) files::iterator) {
                FileTime t = Files.getLastModifiedTime(f);
                if (t.toInstant().isBefore(now.minus(keep)) && Files.deleteIfExists(f)) removed++;
            }
        }
        return removed;
    }

    /** Waits for queued writes (plugin disable). */
    void close() {
        writer.shutdown();
        try {
            writer.awaitTermination(10, TimeUnit.SECONDS);
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        }
    }
}
