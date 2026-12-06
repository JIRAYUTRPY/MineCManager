package com.siamdevcrew.mcm.hat;

import org.bukkit.Material;

/** What /hat does in a situation. Pure, so every rule is unit tested without a server. */
final class HatRules {
    private HatRules() {}

    enum Decision { SPECTATOR, NOTHING_TO_REMOVE, NOT_A_BLOCK, BOUND, REMOVE, WEAR }

    /**
     * @param holding   the main hand holds an item
     * @param block     that item is a wearable block ({@link #wearable})
     * @param wearing   the helmet slot holds an item
     * @param bound     that helmet has Curse of Binding
     * @param creative  creative mode (Curse of Binding does not hold there, as in vanilla)
     */
    static Decision decide(boolean spectator, boolean holding, boolean block, boolean wearing, boolean bound, boolean creative) {
        if (spectator) return Decision.SPECTATOR;
        if (holding && !block) return Decision.NOT_A_BLOCK;
        if (!holding && !wearing) return Decision.NOTHING_TO_REMOVE;
        if (wearing && bound && !creative) return Decision.BOUND;
        return holding ? Decision.WEAR : Decision.REMOVE;
    }

    /**
     * Blocks only: anything whose item places a block, full or not (stone, glass, slabs, stairs, flowers,
     * saplings, carpets, heads and skulls, banners, candles, lanterns, signs). Items that are not blocks
     * (tools, weapons, armour, food, potions, buckets, seeds, redstone dust) are refused.
     */
    static boolean wearable(Material m) {
        return m != null && !m.isAir() && m.isItem() && m.isBlock();
    }
}
