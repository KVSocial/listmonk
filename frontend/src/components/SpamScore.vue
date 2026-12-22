<template>
  <div v-if="result" class="spam-score" data-cy="spam-score">
    <div class="spam-score-summary">
      <strong>{{ $t('campaigns.spamScore') }}</strong>
      <b-tag :type="levelType" data-cy="spam-score-value">
        {{ result.score }}% · {{ $t(`campaigns.spamScore.${result.level}`) }}
      </b-tag>
      <span class="has-text-grey">
        {{ $t('campaigns.spamScoreCounts', { found: result.count, words: result.words }) }}
      </span>
      <b-tooltip :label="$t('campaigns.spamScoreHelp')" type="is-dark" position="is-bottom" multilined
        size="is-large" :triggers="['hover', 'focus']">
        <span class="spam-score-help is-size-7 has-text-grey" tabindex="0">{{ $t('campaigns.spamScoreHow') }}</span>
      </b-tooltip>
      <span v-if="isShort" class="has-text-grey is-size-7">{{ $t('campaigns.spamScoreShort') }}</span>
    </div>

    <div v-if="result.matches.length > 0" class="spam-score-words is-size-7" :class="{ 'is-open': isOpen }">
      <span ref="words" class="spam-score-list" data-cy="spam-score-words">
        <span v-for="m in result.matches" :key="m.phrase" class="spam-score-word">
          {{ m.phrase }}<template v-if="m.count > 1"> ×{{ m.count }}</template>
        </span>
      </span>
      <a v-if="isOpen || isCut" href="#" @click.prevent="isOpen = !isOpen" :aria-expanded="isOpen ? 'true' : 'false'">
        {{ isOpen ? $t('campaigns.spamScoreLess') : $t('campaigns.spamScoreAll') }}
      </a>
    </div>
  </div>
</template>

<script>
// A few spam words move the score of an email this short a lot.
const SHORT_EMAIL_WORDS = 100;

const LEVELS = { low: 'is-success', medium: 'is-warning', high: 'is-danger' };

// Shows how much of an email is made of spam trigger words, while it is being
// written. It emits `change` with the phrases found each time it is updated.
export default {
  props: {
    subject: { type: String, default: '' },
    body: { type: String, default: '' },
    contentType: { type: String, default: '' },
  },

  data() {
    return {
      result: null,
      isOpen: false,
      // The list of words doesn't fit on its line.
      isCut: false,
      timer: null,
    };
  },

  computed: {
    content() {
      return { subject: this.subject || '', body: this.body || '', content_type: this.contentType };
    },

    levelType() {
      return LEVELS[this.result.level];
    },

    isShort() {
      return this.result.count > 0 && this.result.words < SHORT_EMAIL_WORDS;
    },
  },

  methods: {
    measure() {
      const el = this.$refs.words;
      this.isCut = !!el && !this.isOpen && el.scrollWidth > el.clientWidth;
    },

    update() {
      const { content } = this;
      this.$api.getSpamScore(content).then((data) => {
        // The content has changed since. Its own update is on the way.
        if (content !== this.content) {
          return;
        }
        if (!data || !Number.isFinite(data.score) || !LEVELS[data.level]
          || !Number.isInteger(data.count) || !Number.isInteger(data.words) || !Array.isArray(data.matches)) {
          throw new Error('Invalid spam score');
        }
        this.result = data;
        this.$emit('change', data.matches.map((m) => m.phrase));
        this.$nextTick(this.measure);
      }).catch(() => {
        // The last score isn't this content's. The next change tries again.
        if (content === this.content) {
          this.result = null;
          this.$emit('change', []);
        }
      });
    },
  },

  watch: {
    isOpen() {
      this.$nextTick(this.measure);
    },

    content() {
      clearTimeout(this.timer);
      this.timer = setTimeout(this.update, 500);
    },
  },

  mounted() {
    this.update();

    // Also runs when the tab with the editor is opened.
    this.observer = new ResizeObserver(this.measure);
    this.observer.observe(this.$el.parentElement);
  },

  beforeDestroy() {
    this.observer.disconnect();
    clearTimeout(this.timer);
  },
};
</script>
