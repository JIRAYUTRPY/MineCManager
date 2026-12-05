package com.siamdevcrew.mcm;

import java.util.List;
import java.util.Map;
import java.util.UUID;

/** Rank (permission group) operations. The LuckPerms implementation is loaded only when LuckPerms is enabled. */
interface RankService {
    /** Every group: name, display_name, weight. */
    List<Map<String, Object>> groups() throws Exception;

    /** A player's parent groups (global context) and primary group; works for offline players. */
    Map<String, Object> player(UUID uuid) throws Exception;

    /**
     * set (replace the parent groups), add or remove one existing group, then read the player back.
     * With a non-empty {@code within}, set replaces only the groups in that list (a key limited to
     * member/vip/svip never strips mod or admin); empty replaces every parent group.
     */
    Map<String, Object> change(UUID uuid, String name, String group, String action, List<String> within) throws Exception;

    /** A request the service refuses: status and message reach the caller. */
    final class Refused extends RuntimeException {
        final int status;

        Refused(int status, String message) {
            super(message);
            this.status = status;
        }
    }
}
