package com.siamdevcrew.mcm.hat;

import static com.siamdevcrew.mcm.hat.HatRules.Decision.*;
import static org.junit.jupiter.api.Assertions.*;

import org.junit.jupiter.api.Test;

final class HatRulesTest {
    // decide(spectator, holding, block, wearing, bound, creative)
    @Test void wearsABlock() {
        assertEquals(WEAR, HatRules.decide(false, true, true, false, false, false));
        assertEquals(WEAR, HatRules.decide(false, true, true, true, false, false));
    }
    @Test void emptyHandTakesTheHatOff() {
        assertEquals(REMOVE, HatRules.decide(false, false, false, true, false, false));
        assertEquals(NOTHING_TO_REMOVE, HatRules.decide(false, false, false, false, false, false));
    }
    @Test void refusesItemsThatAreNotBlocks() {
        assertEquals(NOT_A_BLOCK, HatRules.decide(false, true, false, false, false, false));
        assertEquals(NOT_A_BLOCK, HatRules.decide(false, true, false, true, true, false));
    }
    @Test void curseOfBindingHoldsOutsideCreative() {
        assertEquals(BOUND, HatRules.decide(false, true, true, true, true, false));
        assertEquals(BOUND, HatRules.decide(false, false, false, true, true, false));
        assertEquals(WEAR, HatRules.decide(false, true, true, true, true, true));
        assertEquals(REMOVE, HatRules.decide(false, false, false, true, true, true));
    }
    @Test void spectatorsCannotUseIt() {
        assertEquals(SPECTATOR, HatRules.decide(true, true, true, false, false, true));
        assertEquals(SPECTATOR, HatRules.decide(true, false, false, true, false, false));
    }
    // HatRules.wearable needs a running server (Material lookups use its registry); it is checked on a
    // real Paper server instead (see docs/paper-hat.md).
}
