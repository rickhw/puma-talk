"""PUMA domain adapters remain source-grounded without importing GPU packages."""
import unittest
from worker.app.analysis_contract import PROMPT_VERSION, validate_chunk


class PumaWorkerContractTests(unittest.TestCase):
    def chunk(self, category='國際與安全', quote='國防預算仍待討論'):
        return {'overview': '受訪者提出討論中的構想，並非已實施成果。',
                'highlights': [{'title': '預算討論', 'detail': '保留討論狀態。', 'segment_id': 0, 'quote': quote}],
                'terms': [{'name_zh': '國防預算', 'name_en': '', 'abbreviation': '', 'aliases': [], 'related': [],
                           'definition': '本段談及尚待討論的國防預算。', 'category': category,
                           'segment_id': 0, 'quote': quote}]}

    def test_puma_categories_and_prompt_identity(self):
        self.assertEqual(PROMPT_VERSION, 'puma-v1')
        value = validate_chunk(self.chunk(), [{'id': 0, 'start': 12, 'end': 16, 'text': '國防預算仍待討論'}])
        self.assertEqual(value['terms'][0]['category'], '國際與安全')
        self.assertEqual(value['highlights'][0]['start'], 12)
        with self.assertRaises(ValueError):
            validate_chunk(self.chunk(category='股市'), [{'id': 0, 'start': 12, 'end': 16, 'text': '國防預算仍待討論'}])

    def test_invented_conclusion_cannot_be_a_quote(self):
        with self.assertRaises(ValueError):
            validate_chunk(self.chunk(quote='國防預算已完成'), [{'id': 0, 'start': 12, 'end': 16, 'text': '國防預算仍待討論'}])


if __name__ == '__main__':
    unittest.main()
